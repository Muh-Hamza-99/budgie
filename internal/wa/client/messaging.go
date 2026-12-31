package client

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"budgie/internal/store"
	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/signal"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
)

// GenerateMessageID creates a WhatsApp-style uppercase hex message ID ("3EB0...").
func GenerateMessageID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "3EB0" + strings.ToUpper(hex.EncodeToString(b[:]))
}

// decryptAndDispatchMessage decrypts incoming <message> stanzas (pkmsg, msg, skmsg),
// updates Signal/SenderKey stores, handles protocol/SKDM sub-messages, emits EventMessage,
// and sends durable <ack> + delivery <receipt>.
func (c *Client) decryptAndDispatchMessage(ctx context.Context, node *waBinary.Node) {
	msgID := node.AttrString("id")
	fromJID, _ := node.AttrJID("from")
	participantJID, hasParticipant := node.AttrJID("participant")
	ts := node.AttrInt("t")
	if ts == 0 {
		ts = time.Now().Unix()
	}
	pushName := node.AttrString("notify")

	chatJID := fromJID.ToNonAD()
	senderJID := fromJID
	if hasParticipant {
		senderJID = participantJID
	}
	recipientJID, hasRecipient := node.AttrJID("recipient")

	// Resolve LID <-> PN mappings from all standard WhatsApp stanza alt-JID attributes.
	if senderAlt, ok := node.AttrJID("sender_pn"); ok && senderJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, senderJID.ToNonAD().String(), senderAlt.ToNonAD().String())
	} else if senderLID, ok := node.AttrJID("sender_lid"); ok && !senderJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, senderLID.ToNonAD().String(), senderJID.ToNonAD().String())
	}
	if partPN, ok := node.AttrJID("participant_pn"); ok && hasParticipant && participantJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, participantJID.ToNonAD().String(), partPN.ToNonAD().String())
	} else if partLID, ok := node.AttrJID("participant_lid"); ok && hasParticipant && !participantJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, partLID.ToNonAD().String(), participantJID.ToNonAD().String())
	}
	if recipPN, ok := node.AttrJID("recipient_pn"); ok && hasRecipient && recipientJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, recipientJID.ToNonAD().String(), recipPN.ToNonAD().String())
	} else if recipLID, ok := node.AttrJID("recipient_lid"); ok && hasRecipient && !recipientJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, recipLID.ToNonAD().String(), recipientJID.ToNonAD().String())
	}

	myJID := c.Device().JID
	myLID := c.Device().LID
	isFromMe := (!myJID.IsEmpty() && senderJID.ToNonAD().User == myJID.User && senderJID.ToNonAD().Server == myJID.Server) ||
		(!myLID.IsEmpty() && senderJID.ToNonAD().User == myLID.User && senderJID.ToNonAD().Server == myLID.Server)
	if isFromMe && hasRecipient && !chatJID.IsGroup() {
		chatJID = recipientJID.ToNonAD()
	}
	category := node.AttrString("category")

	var decrypted *wire.Message
	hadEnc := false
	var lastDecryptErr error
	for _, enc := range node.ChildrenByTag("enc") {
		encType := enc.AttrString("type")
		ct := enc.BytesContent()
		if len(ct) == 0 {
			continue
		}
		hadEnc = true
		pt, err := c.decryptEncChild(ctx, chatJID, senderJID, encType, ct)
		if err != nil {
			lastDecryptErr = err
			c.logger.Printf("decrypt <%s> id=%s from=%s sender=%s failed: %v", encType, msgID, fromJID, senderJID, err)
			continue
		}
		unpadded, err := signal.UnpadMessage(pt)
		if err != nil {
			lastDecryptErr = err
			c.logger.Printf("unpad id=%s failed: %v", msgID, err)
			continue
		}
		parsed, err := wire.UnmarshalMessage(unpadded)
		if err != nil {
			lastDecryptErr = err
			c.logger.Printf("unmarshal e2e id=%s failed: %v", msgID, err)
			continue
		}
		// Always process embedded SenderKeyDistributionMessage before handling body.
		if parsed.SenderKeyDistributionMessage != nil && len(parsed.SenderKeyDistributionMessage.AxolotlSenderKeyDistributionMessage) > 0 {
			gid := parsed.SenderKeyDistributionMessage.GroupID
			if gid == "" {
				gid = chatJID.String()
			}
			_ = c.storeSenderKeyDistribution(ctx, gid, senderJID.SignalAddress(), parsed.SenderKeyDistributionMessage.AxolotlSenderKeyDistributionMessage)
			if encSender := c.encryptionIdentityFor(ctx, senderJID); encSender.SignalAddress() != senderJID.SignalAddress() {
				_ = c.storeSenderKeyDistribution(ctx, gid, encSender.SignalAddress(), parsed.SenderKeyDistributionMessage.AxolotlSenderKeyDistributionMessage)
			}
		}
		decrypted = &parsed
	}

	// Send durable ack back to server with JID-typed attrs so server pops from offline queue.
	c.sendAck(ctx, node)

	if decrypted == nil {
		if hadEnc && lastDecryptErr != nil && msgID != "" {
			c.sendIncomingRetryReceipt(ctx, node)
		}
		return
	}

	// Send peer_msg receipt for peer-category sync messages from the primary phone.
	if category == "peer" && msgID != "" {
		_ = c.sendNode(ctx, waBinary.Node{
			Tag: "receipt",
			Attrs: waBinary.Attrs{
				"id":   msgID,
				"to":   fromJID,
				"type": "peer_msg",
			},
		})
	}

	// Handle protocol messages (AppState keys & HistorySync notifications).
	if decrypted.ProtocolMessage != nil {
		pm := decrypted.ProtocolMessage
		c.logger.Printf("protocol message id=%s type=%d (hist=%v appstate_keys=%d)", msgID, pm.Type, pm.HistorySyncNotification != nil, len(pm.AppStateSyncKeys))
		if pm.Type == wire.ProtocolTypeAppStateSyncKeyShare && len(pm.AppStateSyncKeys) > 0 {
			for _, k := range pm.AppStateSyncKeys {
				_ = c.store.PutAppStateKey(ctx, store.AppStateKeyRecord{
					KeyID:     k.KeyID,
					KeyData:   k.KeyData,
					Timestamp: k.Timestamp,
				})
			}
		}
		if pm.HistorySyncNotification != nil {
			// Acknowledge history sync notification back to primary phone so linking completes!
			if msgID != "" && !myJID.IsEmpty() {
				_ = c.sendNode(ctx, waBinary.Node{
					Tag: "receipt",
					Attrs: waBinary.Attrs{
						"id":   msgID,
						"type": "hist_sync",
						"to":   myJID.ToNonAD(),
					},
				})
			}
			c.emit(EventHistorySync{Notification: pm.HistorySyncNotification})
		}
	}

	// Unwrap DeviceSentMessage for our own messages echoed from another linked device.
	if decrypted.DeviceSentMessage != nil && decrypted.DeviceSentMessage.DestinationJID != "" {
		if dest, err := types.ParseJID(decrypted.DeviceSentMessage.DestinationJID); err == nil {
			chatJID = dest.ToNonAD()
			isFromMe = true
		}
		if decrypted.DeviceSentMessage.Message != nil {
			decrypted = decrypted.DeviceSentMessage.Message
		}
	}

	c.emit(EventMessage{
		ID:        msgID,
		ChatJID:   chatJID,
		SenderJID: senderJID.ToNonAD(),
		Timestamp: ts,
		PushName:  pushName,
		IsFromMe:  isFromMe,
		Message:   decrypted,
	})

	// Send delivery receipt for messages from other users.
	if !isFromMe && msgID != "" {
		recAttrs := waBinary.Attrs{
			"id": msgID,
			"to": fromJID,
		}
		if hasParticipant {
			recAttrs["participant"] = participantJID
		}
		_ = c.sendNode(ctx, waBinary.Node{Tag: "receipt", Attrs: recAttrs})
	}
}

func (c *Client) sendIncomingRetryReceipt(ctx context.Context, node *waBinary.Node) {
	msgID := node.AttrString("id")
	if msgID == "" {
		return
	}
	retryCount := 1
	if enc, ok := node.ChildByTag("enc"); ok {
		if c := enc.AttrInt("count"); c > 0 {
			retryCount = int(c) + 1
		}
	}
	if retryCount >= 5 {
		return
	}
	var regBytes [4]byte
	binary.BigEndian.PutUint32(regBytes[:], c.Device().RegistrationID)

	attrs := waBinary.Attrs{
		"id":   msgID,
		"type": "retry",
	}
	if from, ok := node.Attrs["from"]; ok {
		attrs["to"] = from
	}
	if participant, ok := node.Attrs["participant"]; ok {
		attrs["participant"] = participant
	}
	if recipient, ok := node.Attrs["recipient"]; ok {
		attrs["recipient"] = recipient
	}
	if ts, ok := node.Attrs["t"]; ok {
		attrs["t"] = ts
	}

	retryAttrs := waBinary.Attrs{
		"count": retryCount,
		"id":    msgID,
		"v":     "1",
	}
	if ts, ok := node.Attrs["t"]; ok {
		retryAttrs["t"] = ts
	}

	c.logger.Printf("sending retry receipt for undecrypted incoming msg id=%s count=%d", msgID, retryCount)
	_ = c.sendNode(ctx, waBinary.Node{
		Tag:   "receipt",
		Attrs: attrs,
		Content: []waBinary.Node{
			{Tag: "retry", Attrs: retryAttrs},
			{Tag: "registration", Content: regBytes[:]},
		},
	})
}

func (c *Client) decryptEncChild(ctx context.Context, chatJID, senderJID types.JID, encType string, ct []byte) ([]byte, error) {
	encSender := c.encryptionIdentityFor(ctx, senderJID)
	addr := encSender.SignalAddress()
	altAddr := senderJID.SignalAddress()
	switch encType {
	case "pkmsg":
		rawRec, err := c.store.GetSession(ctx, addr)
		if err != nil {
			return nil, err
		}
		if len(rawRec) == 0 && altAddr != addr {
			rawRec, _ = c.store.GetSession(ctx, altAddr)
		}
		var rec *signal.SessionRecord
		if len(rawRec) > 0 {
			rec, _ = signal.UnmarshalSessionRecord(rawRec)
		}
		nextRec, pt, usedPKID, usedPK, err := signal.DecryptPreKeyMessage(rec, c.LocalSignalIdentity(), ct, func(id uint32) ([32]byte, bool, error) {
			pk, err := c.store.GetPreKey(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				return [32]byte{}, false, nil
			}
			if err != nil || len(pk.Priv) != 32 {
				return [32]byte{}, false, err
			}
			var k [32]byte
			copy(k[:], pk.Priv)
			return k, true, nil
		})
		if err != nil {
			return nil, err
		}
		if b, err := nextRec.Marshal(); err == nil {
			_ = c.store.PutSession(ctx, addr, b)
		}
		if usedPK {
			_ = c.store.DeletePreKey(ctx, usedPKID)
		}
		return pt, nil

	case "msg":
		useAddr := addr
		rawRec, err := c.store.GetSession(ctx, useAddr)
		if (err != nil || len(rawRec) == 0) && altAddr != addr {
			useAddr = altAddr
			rawRec, err = c.store.GetSession(ctx, useAddr)
		}
		if err != nil || len(rawRec) == 0 {
			return nil, signal.ErrNoSession
		}
		rec, err := signal.UnmarshalSessionRecord(rawRec)
		if err != nil {
			return nil, err
		}
		pt, err := rec.DecryptWhisperMessage(ct)
		if err != nil {
			return nil, err
		}
		if b, err := rec.Marshal(); err == nil {
			_ = c.store.PutSession(ctx, useAddr, b)
		}
		return pt, nil

	case "skmsg":
		useAddr := altAddr
		rawSK, err := c.store.GetSenderKey(ctx, chatJID.String(), useAddr)
		if (err != nil || len(rawSK) == 0) && addr != altAddr {
			useAddr = addr
			rawSK, err = c.store.GetSenderKey(ctx, chatJID.String(), useAddr)
		}
		if err != nil || len(rawSK) == 0 {
			return nil, signal.ErrNoSenderKey
		}
		skRec, err := signal.UnmarshalSenderKeyRecord(rawSK)
		if err != nil {
			return nil, err
		}
		pt, err := skRec.GroupDecrypt(ct)
		if err != nil {
			return nil, err
		}
		if b, err := skRec.Marshal(); err == nil {
			_ = c.store.PutSenderKey(ctx, chatJID.String(), useAddr, b)
		}
		return pt, nil

	default:
		return nil, fmt.Errorf("unsupported enc type %q", encType)
	}
}

func (c *Client) storeSenderKeyDistribution(ctx context.Context, groupID, senderAddr string, raw []byte) error {
	existingRaw, _ := c.store.GetSenderKey(ctx, groupID, senderAddr)
	var rec *signal.SenderKeyRecord
	if len(existingRaw) > 0 {
		rec, _ = signal.UnmarshalSenderKeyRecord(existingRaw)
	}
	next, err := signal.ProcessSenderKeyDistribution(rec, raw)
	if err != nil {
		return err
	}
	b, err := next.Marshal()
	if err != nil {
		return err
	}
	return c.store.PutSenderKey(ctx, groupID, senderAddr, b)
}

// QueryDevices resolves the active device JIDs for a list of users via WhatsApp usync IQ (with DB cache).
func (c *Client) QueryDevices(ctx context.Context, users []types.JID) ([]types.JID, error) {
	var all []types.JID
	var uncached []types.JID
	now := time.Now().Unix()

	for _, u := range users {
		nu := u.ToNonAD()
		if cached, _, ts, err := c.store.GetDeviceListCache(ctx, nu.String()); err == nil && now-ts < 3600 {
			for _, s := range cached {
				if j, err := types.ParseJID(s); err == nil {
					all = append(all, j)
				}
			}
			continue
		}
		uncached = append(uncached, nu)
	}
	if len(uncached) == 0 {
		return all, nil
	}

	userNodes := make([]waBinary.Node, len(uncached))
	for i, u := range uncached {
		userNodes[i] = waBinary.Node{Tag: "user", Attrs: waBinary.Attrs{"jid": u}}
	}
	resp, err := c.sendIQ(ctx, waBinary.Node{
		Tag:   "iq",
		Attrs: waBinary.Attrs{"xmlns": "usync", "type": "get", "to": types.ServerJID},
		Content: []waBinary.Node{{
			Tag:   "usync",
			Attrs: waBinary.Attrs{"sid": GenerateMessageID(), "mode": "query", "last": "true", "index": "0", "context": "message"},
			Content: []waBinary.Node{
				{Tag: "query", Content: []waBinary.Node{{Tag: "devices", Attrs: waBinary.Attrs{"version": "2"}}}},
				{Tag: "list", Content: userNodes},
			},
		}},
	})
	if err != nil {
		return nil, err
	}

	usyncNode, ok := resp.ChildByTag("usync")
	if !ok {
		return all, nil
	}
	listNode, ok := usyncNode.ChildByTag("list")
	if !ok {
		return all, nil
	}
	for _, un := range listNode.ChildrenByTag("user") {
		baseJID, ok := un.AttrJID("jid")
		if !ok {
			continue
		}
		devWrap, ok := un.ChildByTag("devices")
		if !ok {
			continue
		}
		dl, ok := devWrap.ChildByTag("device-list")
		if !ok {
			continue
		}
		var devStrings []string
		for _, d := range dl.ChildrenByTag("device") {
			devID := uint16(d.AttrInt("id"))
			dj := types.JID{User: baseJID.User, Server: baseJID.Server, Device: devID}
			all = append(all, dj)
			devStrings = append(devStrings, dj.String())
		}
		if len(devStrings) > 0 {
			_ = c.store.PutDeviceListCache(ctx, baseJID.ToNonAD().String(), devStrings, "")
		}
	}
	return all, nil
}

// ComputeParticipantHash calculates WhatsApp's "2:<base64url/raw(sha256[:6])>" phash over sorted device JIDs.
func ComputeParticipantHash(devices []types.JID) string {
	strs := make([]string, len(devices))
	for i, d := range devices {
		strs[i] = d.ADString()
	}
	sort.Strings(strs)
	h := sha256.New()
	for _, s := range strs {
		h.Write([]byte(s))
	}
	sum := h.Sum(nil)
	return "2:" + base64.RawStdEncoding.EncodeToString(sum[:6])
}

func (c *Client) makeDeviceIdentityNode() waBinary.Node {
	d := c.Device()
	raw := (&wire.ADVSignedDeviceIdentity{
		Details:             d.ADVDetails,
		AccountSignatureKey: d.ADVAccountSigKey,
		AccountSignature:    d.ADVAccountSig,
		DeviceSignature:     d.ADVDeviceSig,
	}).Marshal()
	return waBinary.Node{
		Tag:     "device-identity",
		Content: raw,
	}
}

// encryptionIdentityFor resolves a PN device JID to its canonical LID device JID when a
// LID mapping exists, matching WhatsApp multi-device Signal session addressing.
func (c *Client) encryptionIdentityFor(ctx context.Context, dev types.JID) types.JID {
	if dev.Server == types.DefaultUserServer {
		if lidStr, ok := c.store.ResolveLIDFromPN(dev.ToNonAD().String()); ok {
			if lidJID, err := types.ParseJID(lidStr); err == nil && !lidJID.IsEmpty() {
				lidJID.Device = dev.Device
				// Migrate any pre-existing PN session to LID if LID session doesn't exist yet.
				if existingLID, _ := c.store.GetSession(ctx, lidJID.SignalAddress()); len(existingLID) == 0 {
					if existingPN, _ := c.store.GetSession(ctx, dev.SignalAddress()); len(existingPN) > 0 {
						_ = c.store.PutSession(ctx, lidJID.SignalAddress(), existingPN)
					}
				}
				return lidJID
			}
		}
	}
	return dev
}

func (c *Client) cacheRecentMessage(id string, chatJID types.JID, msg *wire.Message) {
	c.recentMu.Lock()
	if len(c.recentMsgs) >= 256 {
		clear(c.recentMsgs)
	}
	c.recentMsgs[id] = cachedSentMsg{chatJID: chatJID, msg: msg}
	c.recentMu.Unlock()
}

func stanzaTypeForMessage(msg *wire.Message) string {
	if msg == nil {
		return "text"
	}
	u := msg.Unwrap()
	if u == nil {
		return "text"
	}
	switch {
	case u.ReactionMessage != nil:
		return "reaction"
	case u.ImageMessage != nil || u.VideoMessage != nil || u.AudioMessage != nil || u.DocumentMessage != nil:
		return "media"
	default:
		return "text"
	}
}

// SendMessage encrypts and transmits msg to chatJID (1:1 or group) and returns the message ID.
func (c *Client) SendMessage(ctx context.Context, chatJID types.JID, msg *wire.Message, msgID string) (string, error) {
	if msgID == "" {
		msgID = GenerateMessageID()
	}
	c.cacheRecentMessage(msgID, chatJID.ToNonAD(), msg)
	if chatJID.IsGroup() {
		return c.sendGroupMessage(ctx, chatJID, msg, msgID)
	}
	return c.sendDirectMessage(ctx, chatJID, msg, msgID)
}

// FetchUserLID queries WhatsApp usync for a PN user's LID (and caches its devices/LID mapping).
func (c *Client) FetchUserLID(ctx context.Context, pnJID types.JID) (types.JID, error) {
	pn := pnJID.ToNonAD()
	if lidStr, ok := c.store.ResolveLIDFromPN(pn.String()); ok {
		if j, err := types.ParseJID(lidStr); err == nil && !j.IsEmpty() {
			return j, nil
		}
	}
	resp, err := c.sendIQ(ctx, waBinary.Node{
		Tag:   "iq",
		Attrs: waBinary.Attrs{"xmlns": "usync", "type": "get", "to": types.ServerJID},
		Content: []waBinary.Node{{
			Tag:   "usync",
			Attrs: waBinary.Attrs{"sid": GenerateMessageID(), "mode": "full", "last": "true", "index": "0", "context": "background"},
			Content: []waBinary.Node{
				{Tag: "query", Content: []waBinary.Node{
					{Tag: "devices", Attrs: waBinary.Attrs{"version": "2"}},
					{Tag: "lid"},
				}},
				{Tag: "list", Content: []waBinary.Node{{Tag: "user", Attrs: waBinary.Attrs{"jid": pn}}}},
			},
		}},
	})
	if err != nil {
		return types.JID{}, err
	}
	usyncNode, ok := resp.ChildByTag("usync")
	if !ok {
		return types.JID{}, nil
	}
	listNode, ok := usyncNode.ChildByTag("list")
	if !ok {
		return types.JID{}, nil
	}
	for _, un := range listNode.ChildrenByTag("user") {
		baseJID, ok := un.AttrJID("jid")
		if !ok {
			continue
		}
		if lidNode, ok := un.ChildByTag("lid"); ok {
			if lidJID, ok := lidNode.AttrJID("val"); ok && !lidJID.IsEmpty() {
				_ = c.store.PutLIDMapping(ctx, lidJID.ToNonAD().String(), baseJID.ToNonAD().String())
				return lidJID.ToNonAD(), nil
			}
		}
	}
	return types.JID{}, nil
}

// FetchGroupParticipants queries WhatsApp (w:g2) for a group's live participant list and
// addressing mode, persists participants and LID<->PN mappings, and returns member JIDs.
func (c *Client) FetchGroupParticipants(ctx context.Context, groupJID types.JID) ([]types.JID, string, error) {
	resp, err := c.sendIQ(ctx, waBinary.Node{
		Tag:   "iq",
		Attrs: waBinary.Attrs{"xmlns": "w:g2", "type": "get", "to": groupJID.ToNonAD()},
		Content: []waBinary.Node{{
			Tag:   "query",
			Attrs: waBinary.Attrs{"request": "interactive"},
		}},
	})
	if err != nil {
		return nil, "", err
	}
	groupNode, ok := resp.ChildByTag("group")
	if !ok {
		return nil, "", fmt.Errorf("group info response missing <group>")
	}
	addressingMode := groupNode.AttrString("addressing_mode")
	var members []types.JID
	var dbParts []store.GroupParticipant
	for _, p := range groupNode.ChildrenByTag("participant") {
		pj, ok := p.AttrJID("jid")
		if !ok || pj.IsEmpty() {
			continue
		}
		pj = pj.ToNonAD()
		if pj.IsLID() {
			if pn, ok := p.AttrJID("phone_number"); ok && !pn.IsEmpty() {
				_ = c.store.PutLIDMapping(ctx, pj.String(), pn.ToNonAD().String())
			}
		} else if pj.Server == types.DefaultUserServer {
			if lid, ok := p.AttrJID("lid"); ok && !lid.IsEmpty() {
				_ = c.store.PutLIDMapping(ctx, lid.ToNonAD().String(), pj.String())
			}
		}
		role := p.AttrString("type")
		if role == "" {
			role = "member"
		}
		members = append(members, pj)
		dbParts = append(dbParts, store.GroupParticipant{
			GroupJID:       groupJID.ToNonAD().String(),
			ParticipantJID: pj.String(),
			Role:           role,
		})
	}
	if len(dbParts) > 0 {
		_ = c.store.ReplaceGroupParticipants(ctx, groupJID.ToNonAD().String(), dbParts)
	}
	c.logger.Printf("FetchGroupParticipants group=%s count=%d addressing_mode=%q", groupJID.ToNonAD(), len(members), addressingMode)
	return members, addressingMode, nil
}

func (c *Client) sendDirectMessage(ctx context.Context, toJID types.JID, msg *wire.Message, msgID string) (string, error) {
	myJID := c.Device().JID
	myLID := c.Device().LID

	wireTo := toJID.ToNonAD()
	ownID := myJID.ToNonAD()
	var peerRecipientPN types.JID

	if wireTo.IsLID() {
		if !myLID.IsEmpty() {
			ownID = myLID.ToNonAD()
		}
		if pnStr, ok := c.store.ResolvePNFromLID(wireTo.String()); ok {
			if pn, err := types.ParseJID(pnStr); err == nil {
				peerRecipientPN = pn.ToNonAD()
			}
		}
	} else if wireTo.Server == types.DefaultUserServer && !myLID.IsEmpty() {
		toLID, err := c.FetchUserLID(ctx, wireTo)
		if err == nil && !toLID.IsEmpty() {
			peerRecipientPN = wireTo
			wireTo = toLID.ToNonAD()
			ownID = myLID.ToNonAD()
		}
	}

	targets := []types.JID{wireTo}
	if !ownID.IsEmpty() && (ownID.User != wireTo.User || ownID.Server != wireTo.Server) {
		targets = append(targets, ownID)
	}
	devices, err := c.QueryDevices(ctx, targets)
	if err != nil {
		c.logger.Printf("QueryDevices(%v) failed: %v", targets, err)
		return "", err
	}
	// Filter out our own exact companion device ID.
	var filtered []types.JID
	for _, d := range devices {
		if (!myJID.IsEmpty() && d.User == myJID.User && d.Device == myJID.Device) ||
			(!myLID.IsEmpty() && d.User == myLID.User && d.Device == myLID.Device) {
			continue
		}
		filtered = append(filtered, d)
	}
	if len(filtered) == 0 {
		filtered = []types.JID{wireTo}
	}

	if err := c.ensureSessions(ctx, filtered); err != nil {
		c.logger.Printf("ensureSessions failed: %v", err)
		return "", err
	}

	peerBytes := signal.PadMessage(msg.Marshal())
	ownBytes := signal.PadMessage((&wire.Message{
		DeviceSentMessage: &wire.DeviceSentMessage{
			DestinationJID: wireTo.String(),
			Message:        msg,
		},
	}).Marshal())

	var toNodes []waBinary.Node
	includeIdentity := false
	for _, dev := range filtered {
		payload := peerBytes
		if (!myJID.IsEmpty() && dev.User == myJID.User) || (!myLID.IsEmpty() && dev.User == myLID.User) {
			payload = ownBytes
		}
		encType, ct, err := c.encryptForDevice(ctx, dev, payload)
		if err != nil {
			c.logger.Printf("encryptForDevice(%s) failed: %v", dev, err)
			continue
		}
		if encType == "pkmsg" {
			includeIdentity = true
		}
		toNodes = append(toNodes, waBinary.Node{
			Tag:   "to",
			Attrs: waBinary.Attrs{"jid": dev},
			Content: []waBinary.Node{{
				Tag:     "enc",
				Attrs:   waBinary.Attrs{"v": "2", "type": encType},
				Content: ct,
			}},
		})
	}
	if len(toNodes) == 0 {
		return "", errors.New("send message: failed to encrypt for any recipient device")
	}

	children := []waBinary.Node{{
		Tag:     "participants",
		Content: toNodes,
	}}
	if includeIdentity {
		children = append(children, c.makeDeviceIdentityNode())
	}

	attrs := waBinary.Attrs{
		"id":   msgID,
		"to":   wireTo,
		"type": stanzaTypeForMessage(msg),
	}
	if !peerRecipientPN.IsEmpty() {
		attrs["peer_recipient_pn"] = peerRecipientPN
	}

	c.logger.Printf("sendDirectMessage id=%s to=%s pn=%s devices=%d include_identity=%v", msgID, wireTo, peerRecipientPN, len(toNodes), includeIdentity)
	err = c.sendNode(ctx, waBinary.Node{
		Tag:     "message",
		Attrs:   attrs,
		Content: children,
	})
	return msgID, err
}

func (c *Client) sendGroupMessage(ctx context.Context, groupJID types.JID, msg *wire.Message, msgID string) (string, error) {
	myJID := c.Device().JID
	myLID := c.Device().LID
	mySenderAddr := myJID.SignalAddress()
	if !myLID.IsEmpty() {
		mySenderAddr = myLID.SignalAddress()
	}

	// Load cached participants or fetch live from WhatsApp (w:g2) when empty.
	var memberJIDs []types.JID
	var addressingMode string
	cachedParts, _ := c.store.ListGroupParticipants(ctx, groupJID.String())
	if len(cachedParts) == 0 {
		fetched, mode, ferr := c.FetchGroupParticipants(ctx, groupJID)
		if ferr != nil {
			c.logger.Printf("FetchGroupParticipants(%s) failed: %v", groupJID, ferr)
		} else {
			memberJIDs = fetched
			addressingMode = mode
		}
	} else {
		for _, p := range cachedParts {
			if pj, err := types.ParseJID(p.ParticipantJID); err == nil {
				memberJIDs = append(memberJIDs, pj)
				if pj.IsLID() {
					addressingMode = "lid"
				}
			}
		}
	}

	// Always ensure our own user JID is included so our primary phone receives the SKDM.
	ownTarget := myJID.ToNonAD()
	if addressingMode == "lid" && !myLID.IsEmpty() {
		ownTarget = myLID.ToNonAD()
	}
	if !ownTarget.IsEmpty() {
		hasOwn := false
		for _, m := range memberJIDs {
			if (m.User == myJID.User && !myJID.IsEmpty()) || (m.User == myLID.User && !myLID.IsEmpty()) {
				hasOwn = true
				break
			}
		}
		if !hasOwn {
			memberJIDs = append(memberJIDs, ownTarget)
		}
	}

	// Load or create our local SenderKey for this group.
	rawSK, _ := c.store.GetSenderKey(ctx, groupJID.String(), mySenderAddr)
	var skRec *signal.SenderKeyRecord
	var skDist *signal.SenderKeyDistributionMessage
	var err error
	if len(rawSK) == 0 {
		skRec, skDist, err = signal.CreateSenderKey()
		if err != nil {
			return "", err
		}
	} else {
		skRec, err = signal.UnmarshalSenderKeyRecord(rawSK)
		if err != nil {
			return "", err
		}
		skDist, _ = skRec.CurrentDistribution()
	}

	// Encrypt group payload with SenderKey ("skmsg").
	skCT, err := skRec.GroupEncrypt(signal.PadMessage(msg.Marshal()))
	if err != nil {
		return "", err
	}
	if b, err := skRec.Marshal(); err == nil {
		_ = c.store.PutSenderKey(ctx, groupJID.String(), mySenderAddr, b)
	}

	// Distribute SenderKey to all group participant devices.
	var children []waBinary.Node
	var allDevices []types.JID
	includeIdentity := false
	if len(memberJIDs) > 0 && skDist != nil {
		devs, derr := c.QueryDevices(ctx, memberJIDs)
		if derr != nil {
			c.logger.Printf("sendGroupMessage QueryDevices(%s) failed: %v", groupJID, derr)
		} else if len(devs) > 0 {
			allDevices = devs
			if serr := c.ensureSessions(ctx, devs); serr != nil {
				c.logger.Printf("sendGroupMessage ensureSessions(%s) failed: %v", groupJID, serr)
			}
			skdmPayload := signal.PadMessage((&wire.Message{
				SenderKeyDistributionMessage: &wire.SenderKeyDistributionMessage{
					GroupID:                             groupJID.String(),
					AxolotlSenderKeyDistributionMessage: skDist.Marshal(),
				},
			}).Marshal())
			var toNodes []waBinary.Node
			for _, d := range devs {
				if (!myJID.IsEmpty() && d.User == myJID.User && d.Device == myJID.Device) ||
					(!myLID.IsEmpty() && d.User == myLID.User && d.Device == myLID.Device) {
					continue
				}
				encType, ct, err := c.encryptForDevice(ctx, d, skdmPayload)
				if err != nil {
					c.logger.Printf("sendGroupMessage SKDM encrypt(%s) failed: %v", d, err)
					continue
				}
				if encType == "pkmsg" {
					includeIdentity = true
				}
				toNodes = append(toNodes, waBinary.Node{
					Tag:   "to",
					Attrs: waBinary.Attrs{"jid": d},
					Content: []waBinary.Node{{
						Tag:     "enc",
						Attrs:   waBinary.Attrs{"v": "2", "type": encType},
						Content: ct,
					}},
				})
			}
			if len(toNodes) > 0 {
				children = append(children, waBinary.Node{Tag: "participants", Content: toNodes})
			}
		}
	}

	if includeIdentity {
		children = append(children, c.makeDeviceIdentityNode())
	}
	children = append(children, waBinary.Node{
		Tag:     "enc",
		Attrs:   waBinary.Attrs{"v": "2", "type": "skmsg"},
		Content: skCT,
	})

	attrs := waBinary.Attrs{
		"id":   msgID,
		"to":   groupJID.ToNonAD(),
		"type": stanzaTypeForMessage(msg),
	}
	if addressingMode != "" {
		attrs["addressing_mode"] = addressingMode
	}
	if len(allDevices) > 0 {
		attrs["phash"] = ComputeParticipantHash(allDevices)
	}

	c.logger.Printf("sendGroupMessage id=%s to=%s members=%d devices=%d include_identity=%v mode=%q", msgID, groupJID.ToNonAD(), len(memberJIDs), len(allDevices), includeIdentity, addressingMode)
	err = c.sendNode(ctx, waBinary.Node{
		Tag:     "message",
		Attrs:   attrs,
		Content: children,
	})
	return msgID, err
}

func (c *Client) handleRetryReceipt(ctx context.Context, node *waBinary.Node) {
	msgID := node.AttrString("id")
	fromJID, _ := node.AttrJID("from")
	partJID, hasPart := node.AttrJID("participant")
	recipJID, hasRecip := node.AttrJID("recipient")
	retryDev := fromJID
	if hasPart {
		retryDev = partJID
	}
	retryNode, _ := node.ChildByTag("retry")
	retryCount := retryNode.AttrString("count")
	if retryCount == "" {
		retryCount = "1"
	}

	c.logger.Printf("handling retry receipt id=%s from=%s retry_dev=%s count=%s", msgID, fromJID, retryDev, retryCount)

	c.recentMu.RLock()
	cached, ok := c.recentMsgs[msgID]
	c.recentMu.RUnlock()
	if !ok || cached.msg == nil {
		c.logger.Printf("retry receipt id=%s not in recent message cache", msgID)
		return
	}

	// If the retry receipt includes a fresh PreKey bundle (keys + registration), re-initialize session.
	encDev := c.encryptionIdentityFor(ctx, retryDev)
	if bundle, err := parsePreKeyBundleNode(*node); err == nil {
		if rec, err := signal.InitSessionFromBundle(c.LocalSignalIdentity(), bundle); err == nil {
			if b, err := rec.Marshal(); err == nil {
				_ = c.store.PutSession(ctx, encDev.SignalAddress(), b)
			}
		}
	} else {
		// Force a fresh session via FetchPreKeys if no inline bundle was attached.
		_ = c.store.DeleteSession(ctx, encDev.SignalAddress())
		_ = c.ensureSessions(ctx, []types.JID{retryDev})
	}

	myJID := c.Device().JID
	myLID := c.Device().LID
	msgCopy := *cached.msg
	var payload []byte
	if cached.chatJID.IsGroup() {
		mySenderAddr := myJID.SignalAddress()
		if !myLID.IsEmpty() {
			mySenderAddr = myLID.SignalAddress()
		}
		if rawSK, err := c.store.GetSenderKey(ctx, cached.chatJID.String(), mySenderAddr); err == nil && len(rawSK) > 0 {
			if skRec, err := signal.UnmarshalSenderKeyRecord(rawSK); err == nil {
				if skDist, err := skRec.CurrentDistribution(); err == nil {
					msgCopy.SenderKeyDistributionMessage = &wire.SenderKeyDistributionMessage{
						GroupID:                             cached.chatJID.String(),
						AxolotlSenderKeyDistributionMessage: skDist.Marshal(),
					}
				}
			}
		}
		payload = signal.PadMessage(msgCopy.Marshal())
	} else if (!myJID.IsEmpty() && retryDev.User == myJID.User) || (!myLID.IsEmpty() && retryDev.User == myLID.User) {
		payload = signal.PadMessage((&wire.Message{
			DeviceSentMessage: &wire.DeviceSentMessage{
				DestinationJID: cached.chatJID.String(),
				Message:        &msgCopy,
			},
		}).Marshal())
	} else {
		payload = signal.PadMessage(msgCopy.Marshal())
	}

	encType, ct, err := c.encryptForDevice(ctx, retryDev, payload)
	if err != nil {
		c.logger.Printf("retry re-encrypt id=%s dev=%s failed: %v", msgID, retryDev, err)
		return
	}
	content := []waBinary.Node{{
		Tag:     "enc",
		Attrs:   waBinary.Attrs{"v": "2", "type": encType, "count": retryCount},
		Content: ct,
	}}
	if encType == "pkmsg" {
		content = append(content, c.makeDeviceIdentityNode())
	}
	attrs := waBinary.Attrs{
		"id":   msgID,
		"to":   fromJID,
		"type": stanzaTypeForMessage(cached.msg),
	}
	if !cached.chatJID.IsGroup() {
		attrs["device_fanout"] = "false"
	}
	if hasPart {
		attrs["participant"] = partJID
	}
	if hasRecip {
		attrs["recipient"] = recipJID
	}
	if err := c.sendNode(ctx, waBinary.Node{Tag: "message", Attrs: attrs, Content: content}); err != nil {
		c.logger.Printf("retry resend id=%s failed: %v", msgID, err)
	} else {
		c.logger.Printf("retry resent id=%s to=%s type=%s count=%s", msgID, retryDev, encType, retryCount)
	}
}

func (c *Client) ensureSessions(ctx context.Context, devices []types.JID) error {
	var missing []types.JID
	for _, d := range devices {
		encDev := c.encryptionIdentityFor(ctx, d)
		raw, err := c.store.GetSession(ctx, encDev.SignalAddress())
		if err != nil || len(raw) == 0 {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	bundles, err := c.FetchPreKeys(ctx, missing)
	if err != nil {
		return err
	}
	local := c.LocalSignalIdentity()
	for jid, bundle := range bundles {
		rec, err := signal.InitSessionFromBundle(local, bundle)
		if err != nil {
			c.logger.Printf("InitSessionFromBundle(%s) failed: %v", jid, err)
			continue
		}
		encDev := c.encryptionIdentityFor(ctx, jid)
		if b, err := rec.Marshal(); err == nil {
			_ = c.store.PutSession(ctx, encDev.SignalAddress(), b)
		}
	}
	return nil
}

func (c *Client) encryptForDevice(ctx context.Context, dev types.JID, plaintext []byte) (string, []byte, error) {
	encDev := c.encryptionIdentityFor(ctx, dev)
	raw, err := c.store.GetSession(ctx, encDev.SignalAddress())
	if err != nil || len(raw) == 0 {
		return "", nil, signal.ErrNoSession
	}
	rec, err := signal.UnmarshalSessionRecord(raw)
	if err != nil {
		return "", nil, err
	}
	encType, ct, err := rec.Encrypt(plaintext)
	if err != nil {
		return "", nil, err
	}
	if b, err := rec.Marshal(); err == nil {
		_ = c.store.PutSession(ctx, encDev.SignalAddress(), b)
	}
	return encType, ct, nil
}

// SendText sends a plain text message to chatJID.
func (c *Client) SendText(ctx context.Context, chatJID types.JID, text string) (string, error) {
	return c.SendMessage(ctx, chatJID, &wire.Message{Conversation: text}, "")
}

// SendReply sends a quoted reply to a specific message ID.
func (c *Client) SendReply(ctx context.Context, chatJID types.JID, replyToID, replyToSender, replyQuote, text string) (string, error) {
	return c.SendMessage(ctx, chatJID, &wire.Message{
		ExtendedTextMessage: &wire.ExtendedTextMessage{
			Text: text,
			ContextInfo: &wire.ContextInfo{
				StanzaID:      replyToID,
				Participant:   replyToSender,
				QuotedMessage: &wire.Message{Conversation: replyQuote},
			},
		},
	}, "")
}

// SendReaction sends an emoji reaction (or empty string to remove) targeting msgID.
func (c *Client) SendReaction(ctx context.Context, chatJID types.JID, targetMsgID string, targetFromMe bool, emoji string) (string, error) {
	return c.SendMessage(ctx, chatJID, &wire.Message{
		ReactionMessage: &wire.ReactionMessage{
			Key: wire.MessageKey{
				RemoteJID: chatJID.ToNonAD().String(),
				FromMe:    targetFromMe,
				HasFromMe: true,
				ID:        targetMsgID,
			},
			Text:              emoji,
			SenderTimestampMS: time.Now().UnixMilli(),
		},
	}, "")
}

// MarkRead sends a WhatsApp read receipt for the provided message IDs.
func (c *Client) MarkRead(ctx context.Context, chatJID, senderJID types.JID, msgIDs []string) error {
	if len(msgIDs) == 0 {
		return nil
	}
	attrs := waBinary.Attrs{
		"to":   chatJID.ToNonAD(),
		"type": "read",
		"id":   msgIDs[0],
		"t":    time.Now().Unix(),
	}
	if chatJID.IsGroup() && !senderJID.IsEmpty() {
		attrs["participant"] = senderJID.ToNonAD()
	}
	var content any
	if len(msgIDs) > 1 {
		items := make([]waBinary.Node, 0, len(msgIDs)-1)
		for _, id := range msgIDs[1:] {
			items = append(items, waBinary.Node{Tag: "item", Attrs: waBinary.Attrs{"id": id}})
		}
		content = []waBinary.Node{{Tag: "list", Content: items}}
	}
	return c.sendNode(ctx, waBinary.Node{Tag: "receipt", Attrs: attrs, Content: content})
}

// SendChatPresence sends typing ("composing") or "paused" indicator to chatJID.
func (c *Client) SendChatPresence(ctx context.Context, chatJID types.JID, state string) error {
	if state != "composing" {
		state = "paused"
	}
	return c.sendNode(ctx, waBinary.Node{
		Tag:     "chatstate",
		Attrs:   waBinary.Attrs{"to": chatJID.ToNonAD()},
		Content: []waBinary.Node{{Tag: state}},
	})
}
