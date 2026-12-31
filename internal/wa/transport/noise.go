package transport

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"

	"budgie/internal/wa/xeddsa"
)

// NoiseState implements Noise_XX_25519_AESGCM_SHA256 handshake state transitions.
type NoiseState struct {
	hash    [32]byte
	salt    [32]byte
	cipher  cipher.AEAD
	counter uint32
}

// NewNoiseState initializes a Noise_XX handshake with pattern and protocol prologue header.
func NewNoiseState(pattern string, header []byte) *NoiseState {
	ns := &NoiseState{}
	if len(pattern) == 32 {
		copy(ns.hash[:], pattern)
	} else {
		ns.hash = sha256.Sum256([]byte(pattern))
	}
	ns.salt = ns.hash
	ns.cipher = mustAESGCM(ns.hash[:])
	ns.Authenticate(header)
	return ns
}

// Authenticate mixes data into the running handshake transcript hash h = SHA256(h || data).
func (ns *NoiseState) Authenticate(data []byte) {
	h := sha256.New()
	h.Write(ns.hash[:])
	h.Write(data)
	h.Sum(ns.hash[:0])
}

// MixDH performs X25519(priv, pub) and mixes the shared secret into salt & cipher key.
func (ns *NoiseState) MixDH(priv, pub [32]byte) error {
	secret, err := xeddsa.X25519(priv, pub)
	if err != nil {
		return fmt.Errorf("noise x25519: %w", err)
	}
	return ns.MixKey(secret[:])
}

// MixKey derives new (salt, key) via HKDF-SHA256 and resets the AEAD nonce counter.
func (ns *NoiseState) MixKey(ikm []byte) error {
	ns.counter = 0
	writeKey, readKey, err := hkdfSplit(ns.salt[:], ikm)
	if err != nil {
		return err
	}
	ns.salt = writeKey
	ns.cipher = mustAESGCM(readKey[:])
	return nil
}

// Encrypt seals plaintext using the handshake AEAD + transcript hash as AD, then authenticates ciphertext.
func (ns *NoiseState) Encrypt(plaintext []byte) []byte {
	iv := makeIV(ns.counter)
	ns.counter++
	ct := ns.cipher.Seal(nil, iv[:], plaintext, ns.hash[:])
	ns.Authenticate(ct)
	return ct
}

// Decrypt opens ciphertext using the handshake AEAD + transcript hash as AD, then authenticates ciphertext.
func (ns *NoiseState) Decrypt(ciphertext []byte) ([]byte, error) {
	iv := makeIV(ns.counter)
	ns.counter++
	pt, err := ns.cipher.Open(nil, iv[:], ciphertext, ns.hash[:])
	if err != nil {
		return nil, err
	}
	ns.Authenticate(ciphertext)
	return pt, nil
}

// Split derives the final post-handshake (write, read) AES-256-GCM ciphers.
func (ns *NoiseState) Split() (writeAEAD, readAEAD cipher.AEAD, err error) {
	w, r, err := hkdfSplit(ns.salt[:], nil)
	if err != nil {
		return nil, nil, err
	}
	return mustAESGCM(w[:]), mustAESGCM(r[:]), nil
}

func hkdfSplit(salt, ikm []byte) (k1, k2 [32]byte, err error) {
	r := hkdf.New(sha256.New, ikm, salt, nil)
	if _, err = io.ReadFull(r, k1[:]); err != nil {
		return k1, k2, fmt.Errorf("noise hkdf k1: %w", err)
	}
	if _, err = io.ReadFull(r, k2[:]); err != nil {
		return k1, k2, fmt.Errorf("noise hkdf k2: %w", err)
	}
	return k1, k2, nil
}

func mustAESGCM(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return aead
}

// makeIV builds the 12-byte big-endian Noise AES-GCM nonce on the stack (zero heap alloc).
func makeIV(counter uint32) [12]byte {
	var iv [12]byte
	binary.BigEndian.PutUint32(iv[8:], counter)
	return iv
}
