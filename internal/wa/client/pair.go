package client

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
	"budgie/internal/wa/xeddsa"
)

var (
	advAccountSigPrefix       = []byte{6, 0}
	advDeviceSigPrefix        = []byte{6, 1}
	advHostedAccountSigPrefix = []byte{6, 5}
)

var (
	ErrPairHMACMismatch = errors.New("wa pair: ADV HMAC mismatch")
	ErrPairSigMismatch  = errors.New("wa pair: ADV account signature invalid")
)

func (c *Client) makeQRCode(ref []byte) string {
	noise := base64.StdEncoding.EncodeToString(c.device.NoiseKey.Pub[:])
	ident := base64.StdEncoding.EncodeToString(c.device.IdentityKey.Pub[:])
	adv := base64.StdEncoding.EncodeToString(c.device.ADVSecret)
	// Client type "9" = OtherWebClient per WhatsApp linked-devices QR spec.
	return fmt.Sprintf("https://wa.me/settings/linked_devices#%s,%s,%s,%s,9", string(ref), noise, ident, adv)
}

func (c *Client) handlePairDevice(ctx context.Context, node *waBinary.Node) {
	// Acknowledge pair-device IQ immediately so the server keeps the session open.
	if err := c.sendNode(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"to":   types.ServerJID,
			"id":   node.AttrString("id"),
			"type": "result",
		},
	}); err != nil {
		c.logger.Printf("pair-device ack send error: %v", err)
	}

	pd, ok := node.ChildByTag("pair-device")
	if !ok {
		return
	}
	var codes []string
	for _, child := range pd.ChildrenByTag("ref") {
		if b := child.BytesContent(); len(b) > 0 {
			codes = append(codes, c.makeQRCode(b))
		}
	}
	c.logger.Printf("pair-device received %d QR refs", len(codes))
	if len(codes) > 0 {
		c.emit(EventQR{Codes: codes})
	}
}

func (c *Client) handlePairSuccess(ctx context.Context, node *waBinary.Node) {
	reqID := node.AttrString("id")
	ps, ok := node.ChildByTag("pair-success")
	if !ok {
		return
	}

	devNode, _ := ps.ChildByTag("device")
	jid, _ := devNode.AttrJID("jid")
	lid, _ := devNode.AttrJID("lid")
	platNode, _ := ps.ChildByTag("platform")
	platform := platNode.AttrString("name")
	identNode, _ := ps.ChildByTag("device-identity")
	rawHMAC := identNode.BytesContent()

	c.logger.Printf("pair-success received: jid=%s lid=%s platform=%s ident_bytes=%d", jid, lid, platform, len(rawHMAC))
	if err := c.verifyAndCompletePairing(ctx, reqID, rawHMAC, jid, lid, platform); err != nil {
		c.logger.Printf("verifyAndCompletePairing FAILED: %v", err)
		c.emit(EventPairError{Err: err})
		return
	}
	c.logger.Printf("pair-device-sign sent successfully for %s", jid)
	c.emit(EventPairSuccess{JID: jid, LID: lid, Platform: platform})
}

func (c *Client) verifyAndCompletePairing(ctx context.Context, reqID string, rawHMAC []byte, jid, lid types.JID, platform string) error {
	hmacContainer, err := wire.UnmarshalADVSignedDeviceIdentityHMAC(rawHMAC)
	if err != nil {
		c.sendPairError(ctx, reqID, 500, "internal-error")
		return fmt.Errorf("unmarshal ADV HMAC: %w", err)
	}

	mac := hmac.New(sha256.New, c.device.ADVSecret)
	if hmacContainer.AccountType == 1 { // HOSTED
		mac.Write(advHostedAccountSigPrefix)
	}
	mac.Write(hmacContainer.Details)
	if !hmac.Equal(mac.Sum(nil), hmacContainer.HMAC) {
		c.sendPairError(ctx, reqID, 401, "hmac-mismatch")
		return ErrPairHMACMismatch
	}

	signed, err := wire.UnmarshalADVSignedDeviceIdentity(hmacContainer.Details)
	if err != nil {
		c.sendPairError(ctx, reqID, 500, "internal-error")
		return fmt.Errorf("unmarshal ADV signed identity: %w", err)
	}
	details, err := wire.UnmarshalADVDeviceIdentity(signed.Details)
	if err != nil {
		c.sendPairError(ctx, reqID, 500, "internal-error")
		return fmt.Errorf("unmarshal ADV details: %w", err)
	}

	acctKey, err := xeddsa.ParseKey32(signed.AccountSignatureKey)
	if err != nil || len(signed.AccountSignature) != 64 {
		c.sendPairError(ctx, reqID, 401, "signature-mismatch")
		return ErrPairSigMismatch
	}
	var acctSig [64]byte
	copy(acctSig[:], signed.AccountSignature)

	prefix := advAccountSigPrefix
	if details.DeviceType == 1 {
		prefix = advHostedAccountSigPrefix
	}
	acctMsg := concatSlices(prefix, signed.Details, c.device.IdentityKey.Pub[:])
	if !xeddsa.Verify(acctKey, acctMsg, acctSig) {
		c.sendPairError(ctx, reqID, 401, "signature-mismatch")
		return ErrPairSigMismatch
	}

	// Sign the pairing confirmation with our companion Signal identity key.
	devMsg := concatSlices(advDeviceSigPrefix, signed.Details, c.device.IdentityKey.Pub[:], signed.AccountSignatureKey)
	devSig, err := xeddsa.Sign(c.device.IdentityKey.Priv, devMsg)
	if err != nil {
		c.sendPairError(ctx, reqID, 500, "internal-error")
		return err
	}

	c.mu.Lock()
	c.device.JID = jid
	c.device.LID = lid
	c.device.Platform = platform
	c.device.ADVDetails = signed.Details
	c.device.ADVAccountSig = signed.AccountSignature
	c.device.ADVAccountSigKey = signed.AccountSignatureKey
	c.device.ADVDeviceSig = devSig[:]
	rec := c.device.ToRecord()
	c.mu.Unlock()

	if err := c.store.SaveDevice(ctx, rec); err != nil {
		c.sendPairError(ctx, reqID, 500, "internal-error")
		return fmt.Errorf("save paired device: %w", err)
	}
	if !lid.IsEmpty() && !jid.IsEmpty() {
		_ = c.store.PutLIDMapping(ctx, lid.ToNonAD().String(), jid.ToNonAD().String())
		mainLID := lid
		mainLID.Device = 0
		_ = c.store.PutIdentity(ctx, mainLID.SignalAddress(), acctKey[:])
	}

	// Wire reply omits AccountSignatureKey per WhatsApp ADV spec.
	replyIdentity := (&wire.ADVSignedDeviceIdentity{
		Details:          signed.Details,
		AccountSignature: signed.AccountSignature,
		DeviceSignature:  devSig[:],
	}).Marshal()

	return c.sendNode(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"to":   types.ServerJID,
			"type": "result",
			"id":   reqID,
		},
		Content: []waBinary.Node{{
			Tag: "pair-device-sign",
			Content: []waBinary.Node{{
				Tag: "device-identity",
				Attrs: waBinary.Attrs{
					"key-index": details.KeyIndex,
				},
				Content: replyIdentity,
			}},
		}},
	})
}

func (c *Client) sendPairError(ctx context.Context, id string, code int, text string) {
	_ = c.sendNode(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"to":   types.ServerJID,
			"type": "error",
			"id":   id,
		},
		Content: []waBinary.Node{{
			Tag:   "error",
			Attrs: waBinary.Attrs{"code": code, "text": text},
		}},
	})
}

func concatSlices(parts ...[]byte) []byte {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
