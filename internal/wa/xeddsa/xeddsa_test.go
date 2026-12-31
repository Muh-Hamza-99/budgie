package xeddsa

import (
	"bytes"
	"testing"
)

func TestXEdDSASignAndVerify(t *testing.T) {
	// Test across multiple random keys so both positive and negative x-sign branches execute.
	for i := 0; i < 32; i++ {
		kp, err := GenerateKeyPair()
		if err != nil {
			t.Fatalf("GenerateKeyPair: %v", err)
		}
		msg := []byte("whatsapp multi-device noise certificate & prekey signature test")
		sig, err := Sign(kp.Priv, msg)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		if !Verify(kp.Pub, msg, sig) {
			t.Fatalf("iteration %d: Verify returned false for valid signature", i)
		}
		// Tampered message must fail.
		badMsg := append([]byte(nil), msg...)
		badMsg[0] ^= 0xFF
		if Verify(kp.Pub, badMsg, sig) {
			t.Fatalf("iteration %d: Verify accepted tampered message", i)
		}
		// Tampered signature must fail.
		badSig := sig
		badSig[10] ^= 0x01
		if Verify(kp.Pub, msg, badSig) {
			t.Fatalf("iteration %d: Verify accepted tampered signature", i)
		}
	}
}

func TestX25519Symmetry(t *testing.T) {
	a, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	s1, err := X25519(a.Priv, b.Pub)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := X25519(b.Priv, a.Pub)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s1[:], s2[:]) {
		t.Fatal("X25519 shared secrets mismatch")
	}
}
