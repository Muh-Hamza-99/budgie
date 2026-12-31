package types

import "testing"

func TestParseAndFormatJID(t *testing.T) {
	cases := []struct {
		in      string
		wantStr string
		sigAddr string
		isGroup bool
		isLID   bool
	}{
		{"15551234567@s.whatsapp.net", "15551234567@s.whatsapp.net", "15551234567.0", false, false},
		{"15551234567:4@s.whatsapp.net", "15551234567:4@s.whatsapp.net", "15551234567.4", false, false},
		{"987654321:2@lid", "987654321:2@lid", "987654321_1.2", false, true},
		{"120363012345@g.us", "120363012345@g.us", "120363012345.0", true, false},
		{"s.whatsapp.net", "s.whatsapp.net", ".0", false, false},
	}

	for _, tc := range cases {
		j, err := ParseJID(tc.in)
		if err != nil {
			t.Fatalf("ParseJID(%q): %v", tc.in, err)
		}
		if got := j.String(); got != tc.wantStr {
			t.Fatalf("ParseJID(%q).String() = %q, want %q", tc.in, got, tc.wantStr)
		}
		if got := j.SignalAddress(); got != tc.sigAddr {
			t.Fatalf("ParseJID(%q).SignalAddress() = %q, want %q", tc.in, got, tc.sigAddr)
		}
		if j.IsGroup() != tc.isGroup || j.IsLID() != tc.isLID {
			t.Fatalf("ParseJID(%q) flags mismatch: group=%v lid=%v", tc.in, j.IsGroup(), j.IsLID())
		}
	}
}

func TestNewADJIDDomains(t *testing.T) {
	pn := NewADJID("1555000", WhatsAppDomain, 3)
	if pn.String() != "1555000:3@s.whatsapp.net" || pn.ActualAgent() != WhatsAppDomain {
		t.Fatalf("unexpected PN ADJID: %+v", pn)
	}
	lid := NewADJID("999111", LIDDomain, 5)
	if lid.String() != "999111:5@lid" || lid.ActualAgent() != LIDDomain {
		t.Fatalf("unexpected LID ADJID: %+v", lid)
	}
	if lid.ToNonAD().String() != "999111@lid" {
		t.Fatalf("unexpected ToNonAD: %s", lid.ToNonAD().String())
	}
}
