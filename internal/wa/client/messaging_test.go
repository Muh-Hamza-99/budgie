package client

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"budgie/internal/store"
	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/media"
	"budgie/internal/wa/signal"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
)

func TestDecryptIncomingPreKeyAndGroupMessages(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "msg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Create receiver client (Bob) and sender identity (Alice).
	bobCli, err := New(ctx, Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	bobCli.device.JID = types.NewADJID("15550002", types.WhatsAppDomain, 1)
	_ = st.SaveDevice(ctx, bobCli.device.ToRecord())

	aliceDev, err := NewFreshDevice()
	if err != nil {
		t.Fatal(err)
	}
	aliceLocal := signal.LocalIdentity{
		RegistrationID: aliceDev.RegistrationID,
		IdentityKey:    aliceDev.IdentityKey,
		SignedPreKeyID: aliceDev.SignedPreKeyID,
		SignedPreKey:   aliceDev.SignedPreKey,
	}

	bobBundle := signal.PreKeyBundle{
		RegistrationID:  bobCli.device.RegistrationID,
		IdentityKey:     bobCli.device.IdentityKey.Pub,
		SignedPreKeyID:  bobCli.device.SignedPreKeyID,
		SignedPreKey:    bobCli.device.SignedPreKey.Pub,
		SignedPreKeySig: bobCli.device.SignedPreKeySig,
	}
	aliceSess, err := signal.InitSessionFromBundle(aliceLocal, bobBundle)
	if err != nil {
		t.Fatal(err)
	}

	// Alice creates a group SenderKey and sends SKDM inside a 1:1 pkmsg, then sends a group skmsg.
	aliceSK, skDist, err := signal.CreateSenderKey()
	if err != nil {
		t.Fatal(err)
	}
	groupJID := types.NewJID("120363999", types.GroupServer)
	aliceJID := types.NewJID("15550001", types.DefaultUserServer)

	encType, pkCT, err := aliceSess.Encrypt(signal.PadMessage((&wire.Message{
		Conversation: "hello bob from alice",
		SenderKeyDistributionMessage: &wire.SenderKeyDistributionMessage{
			GroupID:                             groupJID.String(),
			AxolotlSenderKeyDistributionMessage: skDist.Marshal(),
		},
	}).Marshal()))
	if err != nil || encType != "pkmsg" {
		t.Fatalf("alice encrypt: %q %v", encType, err)
	}

	var got []EventMessage
	bobCli.AddEventHandler(func(evt any) {
		if m, ok := evt.(EventMessage); ok {
			got = append(got, m)
		}
	})

	// Feed 1:1 pkmsg stanza into Bob.
	bobCli.decryptAndDispatchMessage(ctx, &waBinary.Node{
		Tag: "message",
		Attrs: waBinary.Attrs{
			"id":     "MSG-1",
			"from":   aliceJID,
			"t":      "1700000500",
			"notify": "Alice",
		},
		Content: []waBinary.Node{{
			Tag:     "enc",
			Attrs:   waBinary.Attrs{"v": "2", "type": "pkmsg"},
			Content: pkCT,
		}},
	})

	if len(got) != 1 || got[0].Message.ExtractText() != "hello bob from alice" {
		t.Fatalf("1:1 decrypted events = %+v", got)
	}

	// Now feed a group skmsg stanza encrypted by Alice's SenderKey.
	skCT, err := aliceSK.GroupEncrypt(signal.PadMessage((&wire.Message{
		Conversation: "hello group!",
	}).Marshal()))
	if err != nil {
		t.Fatal(err)
	}
	bobCli.decryptAndDispatchMessage(ctx, &waBinary.Node{
		Tag: "message",
		Attrs: waBinary.Attrs{
			"id":          "MSG-2",
			"from":        groupJID,
			"participant": aliceJID,
			"t":           "1700000510",
		},
		Content: []waBinary.Node{{
			Tag:     "enc",
			Attrs:   waBinary.Attrs{"v": "2", "type": "skmsg"},
			Content: skCT,
		}},
	})

	if len(got) != 2 || got[1].ChatJID.String() != groupJID.String() || got[1].Message.ExtractText() != "hello group!" {
		t.Fatalf("group decrypted events = %+v", got)
	}
}

func TestHistorySyncDecodeAndBatchIngest(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "hist.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Build a minimal HistorySync protobuf with 1 conversation + 1 message + 1 LID mapping.
	msgBytes := (&wire.Message{Conversation: "synced from phone history"}).Marshal()
	var wmi []byte
	wmi = wire.AppendBytes(wmi, 1, (wire.MessageKey{RemoteJID: "1555123@s.whatsapp.net", ID: "H-1", FromMe: false, HasFromMe: true}).Marshal())
	wmi = wire.AppendBytes(wmi, 2, msgBytes)
	wmi = wire.AppendUint64(wmi, 3, 1700000900)
	wmi = wire.AppendUint32(wmi, 4, 4) // READ

	var hsm []byte
	hsm = wire.AppendBytes(hsm, 1, wmi)

	var conv []byte
	conv = wire.AppendString(conv, 1, "1555123@s.whatsapp.net")
	conv = wire.AppendBytes(conv, 2, hsm)
	conv = wire.AppendUint64(conv, 5, 1700000900)
	conv = wire.AppendUint32(conv, 6, 2)
	conv = wire.AppendString(conv, 13, "Mom")
	conv = wire.AppendUint32(conv, 24, 1) // pinned

	var lidMap []byte
	lidMap = wire.AppendString(lidMap, 1, "1555123") // field 1 = pnJID
	lidMap = wire.AppendString(lidMap, 2, "777888")  // field 2 = lidJID

	var hsRaw []byte
	hsRaw = wire.AppendUint32(hsRaw, 1, 0) // INITIAL_BOOTSTRAP
	hsRaw = wire.AppendBytes(hsRaw, 2, conv)
	hsRaw = wire.AppendBytes(hsRaw, 15, lidMap)

	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(hsRaw)
	_ = zw.Close()

	decoded, err := DecodeHistorySyncBlob(zbuf.Bytes())
	if err != nil {
		t.Fatalf("DecodeHistorySyncBlob: %v", err)
	}
	cc, mc, err := IngestHistorySync(ctx, st, decoded)
	if err != nil || cc != 1 || mc != 1 {
		t.Fatalf("IngestHistorySync = (%d, %d, %v)", cc, mc, err)
	}

	c, err := st.ResolveChat(ctx, "Mom")
	if err != nil || !c.IsPinned || c.UnreadCount != 2 {
		t.Fatalf("resolved chat = %+v, err=%v", c, err)
	}
	hits, err := st.SearchMessages(ctx, "phone history", "", 5)
	if err != nil || len(hits) != 1 || hits[0].MessageID != "H-1" {
		t.Fatalf("FTS5 hits after history sync = %+v, err=%v", hits, err)
	}
	if pn, ok := st.ResolvePNFromLID("777888@lid"); !ok || pn != "1555123@s.whatsapp.net" {
		t.Fatalf("LID mapping missing: %q %v", pn, ok)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStreamingMediaUploadAndDownloadHTTP(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "media.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var uploadedBlob []byte
	httpCli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.Method {
			case http.MethodPost:
				uploadedBlob, _ = io.ReadAll(r.Body)
				body, _ := json.Marshal(map[string]string{
					"url":         "https://mmg.test/dl/item1",
					"direct_path": "/dl/item1",
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			case http.MethodGet:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(uploadedBlob)),
					Header:     make(http.Header),
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
		}),
	}

	cli, err := New(ctx, Options{Store: st, HTTPClient: httpCli})
	if err != nil {
		t.Fatal(err)
	}

	// Create a 1 MiB random file to upload & download via constant-memory streaming.
	tmpDir := t.TempDir()
	srcPath := filepath.Join(tmpDir, "photo.jpg")
	orig := make([]byte, 1<<20)
	_, _ = rand.Read(orig)
	if err := os.WriteFile(srcPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}

	up, err := cli.UploadMediaFileToBase(ctx, srcPath, media.MediaImage, "https://mmg.test", "test-auth")
	if err != nil {
		t.Fatalf("UploadMediaFileToBase: %v", err)
	}
	if up.FileLength != uint64(len(orig)) || up.DirectPath != "/dl/item1" {
		t.Fatalf("unexpected upload result: %+v", up)
	}

	dstPath := filepath.Join(tmpDir, "downloaded.jpg")
	if err := cli.DownloadMediaURLToFile(ctx, up.URL, up.MediaKey, up.FileSHA256, up.FileEncSHA256, media.MediaImage, dstPath); err != nil {
		t.Fatalf("DownloadMediaURLToFile: %v", err)
	}
	got, err := os.ReadFile(dstPath)
	if err != nil || !bytes.Equal(got, orig) {
		t.Fatalf("downloaded file mismatch (err=%v, len=%d)", err, len(got))
	}
}

func makeTestPreKeyUserNode(jid types.JID, dev *Device, wrapKeys bool) waBinary.Node {
	reg := []byte{
		byte(dev.RegistrationID >> 24),
		byte(dev.RegistrationID >> 16),
		byte(dev.RegistrationID >> 8),
		byte(dev.RegistrationID),
	}
	keyChildren := []waBinary.Node{
		{Tag: "identity", Content: dev.IdentityKey.Pub[:]},
		{Tag: "skey", Content: []waBinary.Node{
			{Tag: "id", Content: uint24Bytes(dev.SignedPreKeyID)},
			{Tag: "value", Content: dev.SignedPreKey.Pub[:]},
			{Tag: "signature", Content: dev.SignedPreKeySig[:]},
		}},
	}
	children := []waBinary.Node{{Tag: "registration", Content: reg}}
	if wrapKeys {
		children = append(children, waBinary.Node{Tag: "keys", Content: keyChildren})
	} else {
		children = append(children, keyChildren...)
	}
	return waBinary.Node{
		Tag:     "user",
		Attrs:   waBinary.Attrs{"jid": jid},
		Content: children,
	}
}

func TestParsePreKeyBundleKeysWrapperAndError(t *testing.T) {
	dev, err := NewFreshDevice()
	if err != nil {
		t.Fatal(err)
	}
	u := makeTestPreKeyUserNode(types.NewJID("15550001", types.DefaultUserServer), dev, true)
	b, err := parsePreKeyBundleNode(u)
	if err != nil {
		t.Fatalf("parsePreKeyBundleNode(<keys>): %v", err)
	}
	if b.RegistrationID != dev.RegistrationID || b.IdentityKey != dev.IdentityKey.Pub {
		t.Fatalf("unexpected bundle: %+v", b)
	}

	errNode := waBinary.Node{Tag: "user", Content: []waBinary.Node{{Tag: "error", Attrs: waBinary.Attrs{"code": "404"}}}}
	if _, err := parsePreKeyBundleNode(errNode); err == nil {
		t.Fatal("expected error for <error> child")
	}
}

func TestSendDirectGroupAndRetryWithDeviceIdentity(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "send.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Verify swapped LID/PN normalization.
	if err := st.PutLIDMapping(ctx, "1555999@s.whatsapp.net", "999888@lid"); err != nil {
		t.Fatal(err)
	}
	if lid, ok := st.ResolveLIDFromPN("1555999@s.whatsapp.net"); !ok || lid != "999888@lid" {
		t.Fatalf("expected normalized LID mapping, got %q %v", lid, ok)
	}

	cli, err := New(ctx, Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	cli.device.JID = types.NewADJID("15550001", types.WhatsAppDomain, 18)
	cli.device.LID = types.NewADJID("111222", types.LIDDomain, 18)
	cli.device.ADVDetails = []byte("adv-details")
	cli.device.ADVAccountSigKey = bytes.Repeat([]byte{0x11}, 32)
	cli.device.ADVAccountSig = bytes.Repeat([]byte{0x22}, 64)
	cli.device.ADVDeviceSig = bytes.Repeat([]byte{0x33}, 64)

	peerDev, err := NewFreshDevice()
	if err != nil {
		t.Fatal(err)
	}
	ownPhoneDev, err := NewFreshDevice()
	if err != nil {
		t.Fatal(err)
	}

	peerPN := types.NewJID("1555999", types.DefaultUserServer)
	peerLID := types.NewJID("999888", types.HiddenUserServer)
	ownLID := types.NewJID("111222", types.HiddenUserServer)
	groupJID := types.NewJID("12036312345", types.GroupServer)

	var sentNodes []waBinary.Node
	cli.sendNodeHook = func(_ context.Context, n waBinary.Node) error {
		sentNodes = append(sentNodes, n)
		return nil
	}
	cli.sendIQHook = func(_ context.Context, n waBinary.Node) (*waBinary.Node, error) {
		switch n.AttrString("xmlns") {
		case "usync":
			usyncNode, _ := n.ChildByTag("usync")
			listNode, _ := usyncNode.ChildByTag("list")
			var respUsers []waBinary.Node
			for _, u := range listNode.ChildrenByTag("user") {
				j, _ := u.AttrJID("jid")
				devs := []waBinary.Node{{Tag: "device", Attrs: waBinary.Attrs{"id": "0"}}}
				if j.User == ownLID.User {
					devs = append(devs, waBinary.Node{Tag: "device", Attrs: waBinary.Attrs{"id": "18"}})
				}
				respUsers = append(respUsers, waBinary.Node{
					Tag:   "user",
					Attrs: waBinary.Attrs{"jid": j},
					Content: []waBinary.Node{{
						Tag:     "devices",
						Content: []waBinary.Node{{Tag: "device-list", Content: devs}},
					}},
				})
			}
			return &waBinary.Node{
				Tag: "iq",
				Content: []waBinary.Node{{
					Tag:     "usync",
					Content: []waBinary.Node{{Tag: "list", Content: respUsers}},
				}},
			}, nil

		case "encrypt":
			keyNode, _ := n.ChildByTag("key")
			var respUsers []waBinary.Node
			for _, u := range keyNode.ChildrenByTag("user") {
				j, _ := u.AttrJID("jid")
				dev := peerDev
				if j.User == ownLID.User {
					dev = ownPhoneDev
				}
				respUsers = append(respUsers, makeTestPreKeyUserNode(j, dev, true))
			}
			return &waBinary.Node{
				Tag:     "iq",
				Content: []waBinary.Node{{Tag: "list", Content: respUsers}},
			}, nil

		case "w:g2":
			return &waBinary.Node{
				Tag: "iq",
				Content: []waBinary.Node{{
					Tag:   "group",
					Attrs: waBinary.Attrs{"id": groupJID.User, "addressing_mode": "lid"},
					Content: []waBinary.Node{
						{Tag: "participant", Attrs: waBinary.Attrs{"jid": peerLID, "phone_number": peerPN}},
						{Tag: "participant", Attrs: waBinary.Attrs{"jid": ownLID, "phone_number": cli.device.JID.ToNonAD()}},
					},
				}},
			}, nil
		}
		return &waBinary.Node{Tag: "iq"}, nil
	}

	// 1. Direct message to PN should route via LID, set peer_recipient_pn, and include <device-identity> on pkmsg.
	dmID, err := cli.SendText(ctx, peerPN, "hello dm")
	if err != nil {
		t.Fatalf("SendText DM: %v", err)
	}
	if len(sentNodes) != 1 {
		t.Fatalf("expected 1 sent node, got %d", len(sentNodes))
	}
	dmNode := sentNodes[0]
	if gotTo, _ := dmNode.AttrJID("to"); gotTo.String() != peerLID.String() {
		t.Fatalf("DM to = %s, want %s", gotTo, peerLID)
	}
	if gotPN, _ := dmNode.AttrJID("peer_recipient_pn"); gotPN.String() != peerPN.String() {
		t.Fatalf("DM peer_recipient_pn = %s, want %s", gotPN, peerPN)
	}
	if _, ok := dmNode.ChildByTag("device-identity"); !ok {
		t.Fatal("DM pkmsg stanza missing <device-identity>")
	}

	// Verify ownPhoneDev can actually decrypt the pkmsg sent to ownLID:0!
	partsNode, _ := dmNode.ChildByTag("participants")
	var ownEnc []byte
	for _, toN := range partsNode.ChildrenByTag("to") {
		if j, _ := toN.AttrJID("jid"); j.User == ownLID.User && j.Device == 0 {
			encN, _ := toN.ChildByTag("enc")
			ownEnc = encN.BytesContent()
		}
	}
	if len(ownEnc) == 0 {
		t.Fatal("missing encrypted payload for own primary phone")
	}
	ownLocal := signal.LocalIdentity{
		RegistrationID: ownPhoneDev.RegistrationID,
		IdentityKey:    ownPhoneDev.IdentityKey,
		SignedPreKeyID: ownPhoneDev.SignedPreKeyID,
		SignedPreKey:   ownPhoneDev.SignedPreKey,
	}
	_, ownPT, _, _, err := signal.DecryptPreKeyMessage(nil, ownLocal, ownEnc, nil)
	if err != nil {
		t.Fatalf("own phone failed to decrypt pkmsg: %v", err)
	}
	unpadded, err := signal.UnpadMessage(ownPT)
	if err != nil {
		t.Fatalf("unpad own DM: %v", err)
	}
	parsedDM, err := wire.UnmarshalMessage(unpadded)
	if err != nil || parsedDM.DeviceSentMessage == nil || parsedDM.DeviceSentMessage.Message.ExtractText() != "hello dm" {
		t.Fatalf("unexpected decrypted DeviceSentMessage: %+v err=%v", parsedDM, err)
	}

	// 2. Group message should fetch w:g2 participants, distribute SKDM + skmsg, and set phash + addressing_mode.
	grpID, err := cli.SendText(ctx, groupJID, "hello group")
	if err != nil {
		t.Fatalf("SendText Group: %v", err)
	}
	if len(sentNodes) != 2 {
		t.Fatalf("expected 2 sent nodes, got %d", len(sentNodes))
	}
	grpNode := sentNodes[1]
	if grpNode.AttrString("addressing_mode") != "lid" || grpNode.AttrString("phash") == "" {
		t.Fatalf("group stanza missing addressing_mode/phash: %+v", grpNode.Attrs)
	}
	if _, ok := grpNode.ChildByTag("participants"); !ok {
		t.Fatal("group stanza missing <participants> SKDM distribution")
	}
	if _, ok := grpNode.ChildByTag("enc"); !ok {
		t.Fatal("group stanza missing <enc type=skmsg>")
	}

	// 3. Retry receipt on group message should resend with count="1" and embedded SKDM.
	cli.handleRetryReceipt(ctx, &waBinary.Node{
		Tag: "receipt",
		Attrs: waBinary.Attrs{
			"id":          grpID,
			"from":        groupJID,
			"participant": ownLID,
			"type":        "retry",
		},
		Content: []waBinary.Node{
			{Tag: "retry", Attrs: waBinary.Attrs{"count": "1"}},
		},
	})
	if len(sentNodes) != 3 {
		t.Fatalf("expected retry resend node (total 3), got %d (dmID=%s)", len(sentNodes), dmID)
	}
	retryNode := sentNodes[2]
	encN, ok := retryNode.ChildByTag("enc")
	if !ok || encN.AttrString("count") != "1" {
		t.Fatalf("retry node missing <enc count=1>: %+v", retryNode)
	}
}

func TestSendAckPreservesJIDsAndIncomingDecryptFailureSendsRetry(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cli, err := New(ctx, Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	var sent []waBinary.Node
	cli.sendNodeHook = func(_ context.Context, n waBinary.Node) error {
		sent = append(sent, n)
		return nil
	}

	fromJID := types.NewJID("15550001", types.DefaultUserServer)
	partJID := types.NewJID("15550002", types.DefaultUserServer)
	grpJID := types.NewJID("120363999", types.GroupServer)

	// 1. Delivery receipt (no "type" attr) must ack with JID-typed "to" and NO "type" attr.
	cli.handleIncomingReceiptNode(ctx, &waBinary.Node{
		Tag: "receipt",
		Attrs: waBinary.Attrs{
			"id":          "R-1",
			"from":        grpJID,
			"participant": partJID,
		},
	})
	if len(sent) != 1 || sent[0].Tag != "ack" {
		t.Fatalf("expected 1 ack node, got %+v", sent)
	}
	if _, ok := sent[0].Attrs["to"].(types.JID); !ok {
		t.Fatalf("ack 'to' must be types.JID, got %T", sent[0].Attrs["to"])
	}
	if _, ok := sent[0].Attrs["participant"].(types.JID); !ok {
		t.Fatalf("ack 'participant' must be types.JID, got %T", sent[0].Attrs["participant"])
	}
	if _, hasType := sent[0].Attrs["type"]; hasType {
		t.Fatalf("delivery receipt ack must omit empty 'type', got %+v", sent[0].Attrs)
	}

	// 2. Notification ack must preserve JID-typed "to" and non-empty "type".
	cli.handleNotificationNode(ctx, &waBinary.Node{
		Tag: "notification",
		Attrs: waBinary.Attrs{
			"id":   "N-1",
			"from": fromJID,
			"type": "account_sync",
		},
	})
	if len(sent) != 2 || sent[1].Tag != "ack" || sent[1].AttrString("type") != "account_sync" {
		t.Fatalf("unexpected notification ack: %+v", sent)
	}
	if _, ok := sent[1].Attrs["to"].(types.JID); !ok {
		t.Fatalf("notification ack 'to' must be types.JID, got %T", sent[1].Attrs["to"])
	}

	// 3. Undecrypted incoming group skmsg must send <ack> AND <receipt type="retry">.
	cli.decryptAndDispatchMessage(ctx, &waBinary.Node{
		Tag: "message",
		Attrs: waBinary.Attrs{
			"id":          "M-SK-1",
			"from":        grpJID,
			"participant": partJID,
			"t":           "1700000999",
		},
		Content: []waBinary.Node{{
			Tag:     "enc",
			Attrs:   waBinary.Attrs{"v": "2", "type": "skmsg"},
			Content: []byte{0x33, 0x01, 0x02, 0x03},
		}},
	})
	if len(sent) != 4 {
		t.Fatalf("expected ack + retry receipt (total 4), got %d: %+v", len(sent), sent)
	}
	if sent[2].Tag != "ack" || sent[3].Tag != "receipt" || sent[3].AttrString("type") != "retry" {
		t.Fatalf("expected ack then retry receipt, got %+v", sent[2:])
	}
	if _, ok := sent[3].ChildByTag("retry"); !ok {
		t.Fatalf("retry receipt missing <retry> child: %+v", sent[3])
	}
	if _, ok := sent[3].ChildByTag("registration"); !ok {
		t.Fatalf("retry receipt missing <registration> child: %+v", sent[3])
	}
}
