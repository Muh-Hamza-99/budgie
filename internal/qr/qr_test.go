package qr

import (
	"strings"
	"testing"
)

func TestEncodeAndRenderWhatsAppPayload(t *testing.T) {
	// Realistic WhatsApp companion pairing QR payload (~200 chars -> Version 9).
	payload := "2@ABC1234567890XYZ,AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=,BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=,CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC="
	code, err := Encode(payload)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if code.Version < 7 || code.Size != 17+4*code.Version {
		t.Fatalf("unexpected version/size: v=%d size=%d", code.Version, code.Size)
	}
	// Verify top-left finder pattern corners are dark.
	if !code.Modules[0][0] || !code.Modules[6][6] || !code.Modules[3][3] {
		t.Fatal("top-left finder pattern malformed")
	}
	rendered := code.RenderHalfBlocks()
	lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")
	wantLines := (code.Size + 4 + 1) / 2
	if len(lines) != wantLines {
		t.Fatalf("rendered lines = %d, want %d", len(lines), wantLines)
	}
}
