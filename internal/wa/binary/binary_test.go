package binary

import (
	"bytes"
	"compress/zlib"
	"testing"

	"budgie/internal/wa/types"
)

func TestMarshalUnmarshalRoundTrip(t *testing.T) {
	orig := Node{
		Tag: "message",
		Attrs: Attrs{
			"id":          "3EB0ABCDEF123456", // Hex8 packed
			"from":        types.NewADJID("15551234567", types.WhatsAppDomain, 2),
			"to":          types.NewADJID("987654321", types.LIDDomain, 1),
			"participant": types.NewJID("120363012345", types.GroupServer),
			"t":           "1700000123", // Nibble8 packed
			"type":        "text",
			"xmlns":       "w:sync:app:state", // DoubleByteToken
		},
		Content: []Node{
			{
				Tag: "enc",
				Attrs: Attrs{
					"v":    "2",
					"type": "pkmsg",
				},
				Content: []byte{0x33, 0x01, 0x02, 0x03, 0xFE, 0xFF},
			},
			{
				Tag:     "meta",
				Attrs:   Attrs{"custom_attr": "hello world 🌍"},
				Content: nil,
			},
		},
	}

	raw, err := Marshal(orig)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if raw[0] != 0 {
		t.Fatalf("expected leading 0x00 flag byte, got %#x", raw[0])
	}

	got, err := Unmarshal(raw)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Tag != "message" {
		t.Fatalf("Tag = %q, want message", got.Tag)
	}
	if got.AttrString("id") != "3EB0ABCDEF123456" {
		t.Fatalf("id = %q", got.AttrString("id"))
	}
	if got.AttrString("xmlns") != "w:sync:app:state" {
		t.Fatalf("xmlns = %q", got.AttrString("xmlns"))
	}
	fromJID, ok := got.AttrJID("from")
	if !ok || fromJID.String() != "15551234567:2@s.whatsapp.net" {
		t.Fatalf("from = %v (%v)", fromJID, ok)
	}
	toJID, ok := got.AttrJID("to")
	if !ok || toJID.String() != "987654321:1@lid" {
		t.Fatalf("to = %v (%v)", toJID, ok)
	}
	enc, ok := got.ChildByTag("enc")
	if !ok || !bytes.Equal(enc.BytesContent(), []byte{0x33, 0x01, 0x02, 0x03, 0xFE, 0xFF}) {
		t.Fatalf("enc child mismatch: %+v", enc)
	}
	meta, ok := got.ChildByTag("meta")
	if !ok || meta.AttrString("custom_attr") != "hello world 🌍" {
		t.Fatalf("meta child mismatch: %+v", meta)
	}
}

func TestUnmarshalZlibCompressedFrame(t *testing.T) {
	orig := Node{
		Tag:     "iq",
		Attrs:   Attrs{"id": "1", "type": "result", "from": types.ServerJID},
		Content: []byte(bytes.Repeat([]byte("budgie-zlib-test"), 64)),
	}
	uncompressed, err := Marshal(orig)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var zbuf bytes.Buffer
	zbuf.WriteByte(0x02) // zlib flag
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(uncompressed[1:])
	_ = zw.Close()

	got, err := Unmarshal(zbuf.Bytes())
	if err != nil {
		t.Fatalf("Unmarshal zlib: %v", err)
	}
	if got.Tag != "iq" || !bytes.Equal(got.BytesContent(), orig.Content.([]byte)) {
		t.Fatalf("zlib round-trip mismatch: %+v", got)
	}
}

func TestUnmarshalTruncatedFailsCleanly(t *testing.T) {
	if _, err := Unmarshal([]byte{0x00, TagList8, 0x05, 0x01}); err == nil {
		t.Fatal("expected error on truncated frame")
	}
}
