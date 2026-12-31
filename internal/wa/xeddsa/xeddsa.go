package xeddsa

import (
	"bytes"
	"crypto/rand"
	"crypto/sha512"
	"errors"
	"fmt"

	"filippo.io/edwards25519"
	"filippo.io/edwards25519/field"
	"golang.org/x/crypto/curve25519"
)

// KeyPair holds a clamped Curve25519 private key and its Montgomery public key.
type KeyPair struct {
	Priv [32]byte
	Pub  [32]byte
}

// GenerateKeyPair creates a fresh random Curve25519 key pair.
func GenerateKeyPair() (KeyPair, error) {
	var priv [32]byte
	if _, err := rand.Read(priv[:]); err != nil {
		return KeyPair{}, fmt.Errorf("xeddsa rand: %w", err)
	}
	return KeyPairFromPrivate(priv)
}

// KeyPairFromPrivate clamps priv and derives the corresponding Curve25519 public key.
func KeyPairFromPrivate(priv [32]byte) (KeyPair, error) {
	clamp(&priv)
	pubSlice, err := curve25519.X25519(priv[:], curve25519.Basepoint)
	if err != nil {
		return KeyPair{}, fmt.Errorf("xeddsa derive pub: %w", err)
	}
	var kp KeyPair
	kp.Priv = priv
	copy(kp.Pub[:], pubSlice)
	return kp, nil
}

// X25519 performs Curve25519 Diffie-Hellman scalar multiplication.
func X25519(priv, pub [32]byte) ([32]byte, error) {
	out, err := curve25519.X25519(priv[:], pub[:])
	if err != nil {
		return [32]byte{}, err
	}
	var shared [32]byte
	copy(shared[:], out)
	return shared, nil
}

func clamp(k *[32]byte) {
	k[0] &= 248
	k[31] &= 127
	k[31] |= 64
}

// Sign computes an XEd25519 signature over msg using Curve25519 private key priv.
func Sign(priv [32]byte, msg []byte) ([64]byte, error) {
	var z [64]byte
	if _, err := rand.Read(z[:]); err != nil {
		return [64]byte{}, err
	}
	return SignDeterministic(priv, msg, z)
}

// SignDeterministic computes an XEd25519 signature with caller-provided 64-byte randomness z.
func SignDeterministic(priv [32]byte, msg []byte, z [64]byte) ([64]byte, error) {
	var sig [64]byte

	// Clamp and load Curve25519 private scalar a.
	a, err := edwards25519.NewScalar().SetBytesWithClamping(priv[:])
	if err != nil {
		return sig, err
	}

	// E = a * B; flip sign of a if x-coordinate sign bit is 1 so A has sign bit 0.
	E := new(edwards25519.Point).ScalarBaseMult(a)
	eb := E.Bytes()
	if eb[31]&0x80 != 0 {
		a.Negate(a)
		eb[31] &= 0x7F
	}
	aBytes := a.Bytes()

	// hash_1(a || M || Z) where prefix = 2^256 - 2 in little-endian (0xFE, 0xFF*31).
	var prefix [32]byte
	prefix[0] = 0xFE
	for i := 1; i < 32; i++ {
		prefix[i] = 0xFF
	}
	rh := sha512.New()
	rh.Write(prefix[:])
	rh.Write(aBytes)
	rh.Write(msg)
	rh.Write(z[:])
	rSum := rh.Sum(nil)
	r, err := edwards25519.NewScalar().SetUniformBytes(rSum)
	if err != nil {
		return sig, err
	}

	R := new(edwards25519.Point).ScalarBaseMult(r)
	rBytes := R.Bytes()

	// h = SHA512(R || A || M) mod L
	hh := sha512.New()
	hh.Write(rBytes)
	hh.Write(eb)
	hh.Write(msg)
	hSum := hh.Sum(nil)
	h, err := edwards25519.NewScalar().SetUniformBytes(hSum)
	if err != nil {
		return sig, err
	}

	// s = (r + h * a) mod L
	s := edwards25519.NewScalar().MultiplyAdd(h, a, r)
	copy(sig[:32], rBytes)
	copy(sig[32:], s.Bytes())
	return sig, nil
}

// Verify verifies an XEd25519 / Signal Curve25519 signature against Montgomery public key pub.
func Verify(pub [32]byte, msg []byte, sig [64]byte) bool {
	// Convert Montgomery u-coordinate to compressed Edwards y = (u - 1) / (u + 1) mod p.
	u, err := new(field.Element).SetBytes(pub[:])
	if err != nil {
		return false
	}
	one := new(field.Element).One()
	num := new(field.Element).Subtract(u, one)
	den := new(field.Element).Add(u, one)
	if den.Equal(new(field.Element).Zero()) == 1 {
		return false
	}
	y := new(field.Element).Multiply(num, new(field.Element).Invert(den))
	aBytes := y.Bytes()

	// Support both XEdDSA (sign bit 0) and legacy Signal Curve25519 signatures (sign bit in sig[63]&0x80).
	signBit := sig[63] & 0x80
	aBytes[31] |= signBit

	sBytes := make([]byte, 32)
	copy(sBytes, sig[32:])
	sBytes[31] &= 0x7F

	s, err := edwards25519.NewScalar().SetCanonicalBytes(sBytes)
	if err != nil {
		return false
	}
	A, err := new(edwards25519.Point).SetBytes(aBytes)
	if err != nil {
		return false
	}
	rBytes := sig[:32]
	if _, err := new(edwards25519.Point).SetBytes(rBytes); err != nil {
		return false
	}

	hh := sha512.New()
	hh.Write(rBytes)
	hh.Write(aBytes)
	hh.Write(msg)
	hSum := hh.Sum(nil)
	h, err := edwards25519.NewScalar().SetUniformBytes(hSum)
	if err != nil {
		return false
	}

	// Check s*B - h*A == R
	negA := new(edwards25519.Point).Negate(A)
	check := new(edwards25519.Point).VarTimeDoubleScalarBaseMult(h, negA, s)
	return bytes.Equal(check.Bytes(), rBytes)
}

// ParseKey32 validates and copies a 32-byte slice into a fixed [32]byte array.
func ParseKey32(b []byte) ([32]byte, error) {
	if len(b) != 32 {
		return [32]byte{}, errors.New("xeddsa: expected 32-byte key")
	}
	var out [32]byte
	copy(out[:], b)
	return out, nil
}
