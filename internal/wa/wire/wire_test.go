package wire

import (
	"bytes"
	"testing"
)

func TestHandshakeMessageRoundTrip(t *testing.T) {
	hm := HandshakeMessage{
		ServerHello: &ServerHello{
			Ephemeral: bytes.Repeat([]byte{0xAA}, 32),
			Static:    bytes.Repeat([]byte{0xBB}, 48),
			Payload:   []byte("encrypted-cert-chain"),
		},
	}
	raw := hm.Marshal()
	got, err := UnmarshalHandshakeMessage(raw)
	if err != nil {
		t.Fatalf("UnmarshalHandshakeMessage: %v", err)
	}
	if got.ServerHello == nil ||
		!bytes.Equal(got.ServerHello.Ephemeral, hm.ServerHello.Ephemeral) ||
		!bytes.Equal(got.ServerHello.Static, hm.ServerHello.Static) ||
		!bytes.Equal(got.ServerHello.Payload, hm.ServerHello.Payload) {
		t.Fatalf("ServerHello mismatch: %+v", got.ServerHello)
	}
}

func TestE2EMessageRoundTrip(t *testing.T) {
	orig := Message{
		ExtendedTextMessage: &ExtendedTextMessage{
			Text: "Replying to @15550001",
			ContextInfo: &ContextInfo{
				StanzaID:     "MSG-100",
				Participant:  "15550001@s.whatsapp.net",
				MentionedJID: []string{"15550001@s.whatsapp.net"},
				QuotedMessage: &Message{
					Conversation: "Original question",
				},
			},
		},
		ReactionMessage: &ReactionMessage{
			Key: MessageKey{
				RemoteJID: "15550001@s.whatsapp.net",
				FromMe:    false,
				HasFromMe: true,
				ID:        "MSG-100",
			},
			Text:              "🔥",
			SenderTimestampMS: 1700000000123,
		},
	}

	raw := orig.Marshal()
	got, err := UnmarshalMessage(raw)
	if err != nil {
		t.Fatalf("UnmarshalMessage: %v", err)
	}
	if got.ExtractText() != "Replying to @15550001" {
		t.Fatalf("ExtractText = %q", got.ExtractText())
	}
	if got.ExtendedTextMessage.ContextInfo.StanzaID != "MSG-100" {
		t.Fatalf("StanzaID mismatch")
	}
	if got.ExtendedTextMessage.ContextInfo.QuotedMessage.Conversation != "Original question" {
		t.Fatalf("QuotedMessage mismatch")
	}
	if got.ReactionMessage == nil || got.ReactionMessage.Text != "🔥" {
		t.Fatalf("ReactionMessage mismatch: %+v", got.ReactionMessage)
	}
}

func TestADVAndCertChainRoundTrip(t *testing.T) {
	det := CertDetails{Serial: 1, IssuerSerial: 0, Key: bytes.Repeat([]byte{0x11}, 32)}
	chain := CertChain{
		Leaf:         &NoiseCertificate{Details: det.Marshal(), Signature: bytes.Repeat([]byte{0x22}, 64)},
		Intermediate: &NoiseCertificate{Details: det.Marshal(), Signature: bytes.Repeat([]byte{0x33}, 64)},
	}
	gotChain, err := UnmarshalCertChain(chain.Marshal())
	if err != nil {
		t.Fatalf("UnmarshalCertChain: %v", err)
	}
	gotDet, err := UnmarshalCertDetails(gotChain.Leaf.Details)
	if err != nil || gotDet.Serial != 1 || !bytes.Equal(gotDet.Key, det.Key) {
		t.Fatalf("CertDetails mismatch: %+v, err=%v", gotDet, err)
	}

	adv := ADVDeviceIdentity{RawID: 99, Timestamp: 1700000000, KeyIndex: 2}
	signed := ADVSignedDeviceIdentity{
		Details:             adv.Marshal(),
		AccountSignatureKey: bytes.Repeat([]byte{0x44}, 32),
		AccountSignature:    bytes.Repeat([]byte{0x55}, 64),
		DeviceSignature:     bytes.Repeat([]byte{0x66}, 64),
	}
	gotSigned, err := UnmarshalADVSignedDeviceIdentity(signed.Marshal())
	if err != nil {
		t.Fatalf("UnmarshalADVSignedDeviceIdentity: %v", err)
	}
	gotAdv, err := UnmarshalADVDeviceIdentity(gotSigned.Details)
	if err != nil || gotAdv.RawID != 99 || gotAdv.KeyIndex != 2 {
		t.Fatalf("ADVDeviceIdentity mismatch: %+v, err=%v", gotAdv, err)
	}
}
