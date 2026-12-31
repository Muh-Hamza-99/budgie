package client

import (
	"context"
	"encoding/binary"
	"fmt"

	"budgie/internal/store"
	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/signal"
	"budgie/internal/wa/types"
	"budgie/internal/wa/xeddsa"
)

const (
	DefaultPreKeyBatch = 50
	MinPreKeyCount     = 5
)

// GetServerPreKeyCount queries WhatsApp for the number of remaining one-time prekeys on server.
func (c *Client) GetServerPreKeyCount(ctx context.Context) (int, error) {
	resp, err := c.sendIQ(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"xmlns": "encrypt",
			"type":  "get",
			"to":    types.ServerJID,
		},
		Content: []waBinary.Node{{Tag: "count"}},
	})
	if err != nil {
		return 0, err
	}
	cntNode, ok := resp.ChildByTag("count")
	if !ok {
		return 0, fmt.Errorf("prekey count response missing <count>")
	}
	return int(cntNode.AttrInt("value")), nil
}

// UploadPreKeys generates and uploads a batch of one-time Curve25519 prekeys + current signed prekey.
func (c *Client) UploadPreKeys(ctx context.Context, count int) error {
	if count <= 0 {
		count = DefaultPreKeyBatch
	}
	nextID, err := c.store.NextPreKeyID(ctx)
	if err != nil {
		return err
	}

	records := make([]store.PreKeyRecord, 0, count)
	keyNodes := make([]waBinary.Node, 0, count)
	for i := 0; i < count; i++ {
		kp, err := xeddsa.GenerateKeyPair()
		if err != nil {
			return err
		}
		id := nextID + uint32(i)
		records = append(records, store.PreKeyRecord{
			KeyID:    id,
			Priv:     kp.Priv[:],
			Pub:      kp.Pub[:],
			Uploaded: true,
		})
		keyNodes = append(keyNodes, waBinary.Node{
			Tag: "key",
			Content: []waBinary.Node{
				{Tag: "id", Content: uint24Bytes(id)},
				{Tag: "value", Content: kp.Pub[:]},
			},
		})
	}
	if err := c.store.PutPreKeys(ctx, records); err != nil {
		return err
	}

	var regBytes [4]byte
	binary.BigEndian.PutUint32(regBytes[:], c.device.RegistrationID)

	_, err = c.sendIQ(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"xmlns": "encrypt",
			"type":  "set",
			"to":    types.ServerJID,
		},
		Content: []waBinary.Node{
			{Tag: "registration", Content: regBytes[:]},
			{Tag: "type", Content: []byte{signal.DJBKeyType}},
			{Tag: "identity", Content: c.device.IdentityKey.Pub[:]},
			{Tag: "list", Content: keyNodes},
			{
				Tag: "skey",
				Content: []waBinary.Node{
					{Tag: "id", Content: uint24Bytes(c.device.SignedPreKeyID)},
					{Tag: "value", Content: c.device.SignedPreKey.Pub[:]},
					{Tag: "signature", Content: c.device.SignedPreKeySig[:]},
				},
			},
		},
	})
	return err
}

// FetchPreKeys downloads X3DH PreKeyBundles for the requested remote device JIDs.
func (c *Client) FetchPreKeys(ctx context.Context, users []types.JID) (map[types.JID]signal.PreKeyBundle, error) {
	if len(users) == 0 {
		return nil, nil
	}
	reqNodes := make([]waBinary.Node, len(users))
	for i, u := range users {
		reqNodes[i] = waBinary.Node{
			Tag:   "user",
			Attrs: waBinary.Attrs{"jid": u, "reason": "identity"},
		}
	}
	resp, err := c.sendIQ(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"xmlns": "encrypt",
			"type":  "get",
			"to":    types.ServerJID,
		},
		Content: []waBinary.Node{{Tag: "key", Content: reqNodes}},
	})
	if err != nil {
		return nil, err
	}

	listNode, ok := resp.ChildByTag("list")
	if !ok {
		return nil, fmt.Errorf("fetch prekeys: missing <list>")
	}
	out := make(map[types.JID]signal.PreKeyBundle, len(users))
	for _, userNode := range listNode.ChildrenByTag("user") {
		jid, ok := userNode.AttrJID("jid")
		if !ok {
			continue
		}
		bundle, err := parsePreKeyBundleNode(userNode)
		if err != nil {
			continue
		}
		out[jid] = bundle
	}
	return out, nil
}

func parsePreKeyBundleNode(u waBinary.Node) (signal.PreKeyBundle, error) {
	var b signal.PreKeyBundle
	if _, hasErr := u.ChildByTag("error"); hasErr {
		return b, fmt.Errorf("server returned prekey error")
	}
	regNode, ok := u.ChildByTag("registration")
	if !ok || len(regNode.BytesContent()) != 4 {
		return b, fmt.Errorf("missing registration")
	}
	b.RegistrationID = binary.BigEndian.Uint32(regNode.BytesContent())

	keysNode := u
	if kn, ok := u.ChildByTag("keys"); ok {
		keysNode = kn
	}

	identNode, ok := keysNode.ChildByTag("identity")
	if !ok {
		return b, fmt.Errorf("missing identity")
	}
	ik, err := xeddsa.ParseKey32(identNode.BytesContent())
	if err != nil {
		return b, err
	}
	b.IdentityKey = ik

	skeyNode, ok := keysNode.ChildByTag("skey")
	if !ok {
		return b, fmt.Errorf("missing skey")
	}
	sidNode, _ := skeyNode.ChildByTag("id")
	svalNode, _ := skeyNode.ChildByTag("value")
	ssigNode, _ := skeyNode.ChildByTag("signature")
	b.SignedPreKeyID = bytesToUint24(sidNode.BytesContent())
	spk, err := xeddsa.ParseKey32(svalNode.BytesContent())
	if err != nil {
		return b, err
	}
	b.SignedPreKey = spk
	if len(ssigNode.BytesContent()) != 64 {
		return b, fmt.Errorf("invalid skey signature len")
	}
	copy(b.SignedPreKeySig[:], ssigNode.BytesContent())

	if keyNode, hasKey := keysNode.ChildByTag("key"); hasKey {
		kidNode, _ := keyNode.ChildByTag("id")
		kvalNode, _ := keyNode.ChildByTag("value")
		if pk, err := xeddsa.ParseKey32(kvalNode.BytesContent()); err == nil {
			b.PreKeyID = bytesToUint24(kidNode.BytesContent())
			b.PreKey = pk
			b.HasPreKey = true
		}
	}
	return b, nil
}

func uint24Bytes(v uint32) []byte {
	return []byte{byte(v >> 16), byte(v >> 8), byte(v)}
}

func bytesToUint24(b []byte) uint32 {
	switch len(b) {
	case 3:
		return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
	case 4:
		return binary.BigEndian.Uint32(b)
	default:
		return 0
	}
}
