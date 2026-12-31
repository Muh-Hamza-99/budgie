package client

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
	// Resolve LID <-> PN if available.
	if senderAlt, ok := node.AttrJID("sender_pn"); ok && senderJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, senderJID.ToNonAD().String(), senderAlt.ToNonAD().String())
	} else if senderLID, ok := node.AttrJID("sender_lid"); ok && !senderJID.IsLID() {
		_ = c.store.PutLIDMapping(ctx, senderLID.ToNonAD().String(), senderJID.ToNonAD().String())
	}

	myJID := c.Device().JID
	isFromMe := !myJID.IsEmpty() && senderJID.ToNonAD().User == myJID.User && senderJID.ToNonAD().Server == myJID.Server
	category := node.AttrString("category")

	var decrypted *wire.Message
	for _, enc := range node.ChildrenByTag("enc") {
		encType := enc.AttrString("type")
		ct := enc.BytesContent()
		if len(ct) == 0 {
			continue
		}
		pt, err := c.decryptEncChild(ctx, chatJID, senderJID, encType, ct)
		if err != nil {
			c.logger.Printf("decrypt <%s> id=%s from=%s failed: %v", encType, msgID, senderJID, err)
			continue
		}
		unpadded, err := signal.UnpadMessage(pt)
		if err != nil {
			c.logger.Printf("unpad id=%s failed: %v", msgID, err)
			continue
		}
		parsed, err := wire.UnmarshalMessage(unpadded)
		if err != nil {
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
		}
		decrypted = &parsed
	}

	// Send durable ack back to server.
	ackAttrs := waBinary.Attrs{
		"id":    msgID,
		"to":    fromJID,
		"class": "message",
	}
	if hasParticipant {
		ackAttrs["participant"] = participantJID
	}
	if err := c.sendNode(ctx, waBinary.Node{Tag: "ack", Attrs: ackAttrs}); err != nil {
		c.logger.Printf("ack message id=%s failed: %v", msgID, err)
	}

	if decrypted == nil {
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

func (c *Client) decryptEncChild(ctx context.Context, chatJID, senderJID types.JID, encType string, ct []byte) ([]byte, error) {
	addr := senderJID.SignalAddress()
	switch encType {
	case "pkmsg":
		rawRec, err := c.store.GetSession(ctx, addr)
		if err != nil {
			return nil, err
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
		rawRec, err := c.store.GetSession(ctx, addr)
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
			_ = c.store.PutSession(ctx, addr, b)
		}
		return pt, nil

	case "skmsg":
		rawSK, err := c.store.GetSenderKey(ctx, chatJID.String(), addr)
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
			_ = c.store.PutSenderKey(ctx, chatJID.String(), addr, b)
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

// ComputeParticipantHash calculates WhatsApp's "2:<base64(sha256[:6])>" phash over sorted device JIDs.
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
	return "2:" + base64.StdEncoding.EncodeToString(sum[:6])
}

// SendMessage encrypts and transmits msg to chatJID (1:1 or group) and returns the message ID.
func (c *Client) SendMessage(ctx context.Context, chatJID types.JID, msg *wire.Message, msgID string) (string, error) {
	if msgID == "" {
		msgID = GenerateMessageID()
	}
	if chatJID.IsGroup() {
		return c.sendGroupMessage(ctx, chatJID, msg, msgID)
	}
	return c.sendDirectMessage(ctx, chatJID, msg, msgID)
}

func (c *Client) sendDirectMessage(ctx context.Context, toJID types.JID, msg *wire.Message, msgID string) (string, error) {
	myJID := c.Device().JID
	targets := []types.JID{toJID.ToNonAD()}
	if !myJID.IsEmpty() && myJID.User != toJID.User {
		targets = append(targets, myJID.ToNonAD())
	}
	devices, err := c.QueryDevices(ctx, targets)
	if err != nil {
		return "", err
	}
	// Filter out our own exact device ID.
	var filtered []types.JID
	for _, d := range devices {
		if d.User == myJID.User && d.Device == myJID.Device {
			continue
		}
		filtered = append(filtered, d)
	}
	if len(filtered) == 0 {
		filtered = []types.JID{toJID.ToNonAD()}
	}

	if err := c.ensureSessions(ctx, filtered); err != nil {
		return "", err
	}

	phash := ComputeParticipantHash(filtered)
	peerBytes := signal.PadMessage(msg.Marshal())
	ownBytes := signal.PadMessage((&wire.Message{
		DeviceSentMessage: &wire.DeviceSentMessage{
			DestinationJID: toJID.ToNonAD().String(),
			Message:        msg,
			Phash:          phash,
		},
	}).Marshal())

	var toNodes []waBinary.Node
	for _, dev := range filtered {
		payload := peerBytes
		if !myJID.IsEmpty() && dev.User == myJID.User {
			payload = ownBytes
		}
		encType, ct, err := c.encryptForDevice(ctx, dev, payload)
		if err != nil {
			continue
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

	err = c.sendNode(ctx, waBinary.Node{
		Tag: "message",
		Attrs: waBinary.Attrs{
			"id":    msgID,
			"to":    toJID.ToNonAD(),
			"type":  "text",
			"phash": phash,
		},
		Content: []waBinary.Node{{
			Tag:     "participants",
			Content: toNodes,
		}},
	})
	return msgID, err
}

func (c *Client) sendGroupMessage(ctx context.Context, groupJID types.JID, msg *wire.Message, msgID string) (string, error) {
	myJID := c.Device().JID
	myAddr := myJID.SignalAddress()

	// Load or create our local SenderKey for this group.
	rawSK, _ := c.store.GetSenderKey(ctx, groupJID.String(), myAddr)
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
		_ = c.store.PutSenderKey(ctx, groupJID.String(), myAddr, b)
	}

	// Distribute SenderKey to known group participants when available.
	var children []waBinary.Node
	participants, _ := c.store.ListGroupParticipants(ctx, groupJID.String())
	if len(participants) > 0 && skDist != nil {
		memberJIDs := make([]types.JID, 0, len(participants))
		for _, p := range participants {
			if pj, err := types.ParseJID(p.ParticipantJID); err == nil {
				memberJIDs = append(memberJIDs, pj)
			}
		}
		if devs, err := c.QueryDevices(ctx, memberJIDs); err == nil && len(devs) > 0 {
			_ = c.ensureSessions(ctx, devs)
			skdmPayload := signal.PadMessage((&wire.Message{
				SenderKeyDistributionMessage: &wire.SenderKeyDistributionMessage{
					GroupID:                             groupJID.String(),
					AxolotlSenderKeyDistributionMessage: skDist.Marshal(),
				},
			}).Marshal())
			var toNodes []waBinary.Node
			for _, d := range devs {
				if d.User == myJID.User && d.Device == myJID.Device {
					continue
				}
				encType, ct, err := c.encryptForDevice(ctx, d, skdmPayload)
				if err != nil {
					continue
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

	children = append(children, waBinary.Node{
		Tag:     "enc",
		Attrs:   waBinary.Attrs{"v": "2", "type": "skmsg"},
		Content: skCT,
	})

	err = c.sendNode(ctx, waBinary.Node{
		Tag:     "message",
		Attrs:   waBinary.Attrs{"id": msgID, "to": groupJID.ToNonAD(), "type": "text"},
		Content: children,
	})
	return msgID, err
}

func (c *Client) ensureSessions(ctx context.Context, devices []types.JID) error {
	var missing []types.JID
	for _, d := range devices {
		raw, err := c.store.GetSession(ctx, d.SignalAddress())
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
			continue
		}
		if b, err := rec.Marshal(); err == nil {
			_ = c.store.PutSession(ctx, jid.SignalAddress(), b)
		}
	}
	return nil
}

func (c *Client) encryptForDevice(ctx context.Context, dev types.JID, plaintext []byte) (string, []byte, error) {
	raw, err := c.store.GetSession(ctx, dev.SignalAddress())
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
		_ = c.store.PutSession(ctx, dev.SignalAddress(), b)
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
