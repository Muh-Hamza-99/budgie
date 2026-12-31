package signal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

const (
	VersionByte byte = 0x33 // Signal Protocol v3: (3 << 4) | 3
	DJBKeyType  byte = 0x05
	MACLen           = 8
)

var (
	ErrInvalidPadding   = errors.New("signal: invalid pkcs7 padding")
	ErrInvalidMAC       = errors.New("signal: message MAC mismatch")
	ErrInvalidSignature = errors.New("signal: signature verification failed")
	ErrInvalidVersion   = errors.New("signal: unsupported protocol version")
	ErrNoSession        = errors.New("signal: no session found")
	ErrNoSenderKey      = errors.New("signal: no sender key found")
	ErrKeyTooOld        = errors.New("signal: message counter too old")
)

func encodeDJBPub(pub [32]byte) []byte {
	out := make([]byte, 33)
	out[0] = DJBKeyType
	copy(out[1:], pub[:])
	return out
}

func decodeDJBPub(b []byte) ([32]byte, error) {
	var pub [32]byte
	switch len(b) {
	case 33:
		if b[0] != DJBKeyType {
			return pub, fmt.Errorf("signal: unexpected key prefix 0x%02x", b[0])
		}
		copy(pub[:], b[1:])
		return pub, nil
	case 32:
		copy(pub[:], b)
		return pub, nil
	default:
		return pub, fmt.Errorf("signal: invalid pubkey length %d", len(b))
	}
}

func hmacSHA256(key, data []byte) [32]byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	var out [32]byte
	m.Sum(out[:0])
	return out
}

func deriveHKDF(ikm, salt []byte, info string, n int) ([]byte, error) {
	if salt == nil {
		salt = make([]byte, 32)
	}
	r := hkdf.New(sha256.New, ikm, salt, []byte(info))
	out := make([]byte, n)
	if _, err := io.ReadFull(r, out); err != nil {
		return nil, err
	}
	return out, nil
}

// deriveRootAndChain performs KDF_RK(rootKey, dhOut) -> (newRootKey, newChainKey).
func deriveRootAndChain(rootKey [32]byte, dhOut [32]byte) (newRoot, newChain [32]byte, err error) {
	derived, err := deriveHKDF(dhOut[:], rootKey[:], "WhisperRatchet", 64)
	if err != nil {
		return newRoot, newChain, err
	}
	copy(newRoot[:], derived[:32])
	copy(newChain[:], derived[32:64])
	return newRoot, newChain, nil
}

// stepChainKey advances a Signal chain key and derives (cipherKey, macKey, iv).
func stepChainKey(chainKey [32]byte) (nextChain, cipherKey, macKey [32]byte, iv [16]byte, err error) {
	msgSeed := hmacSHA256(chainKey[:], []byte{0x01})
	nextChain = hmacSHA256(chainKey[:], []byte{0x02})
	derived, err := deriveHKDF(msgSeed[:], nil, "WhisperMessageKeys", 80)
	if err != nil {
		return
	}
	copy(cipherKey[:], derived[0:32])
	copy(macKey[:], derived[32:64])
	copy(iv[:], derived[64:80])
	return
}

// stepSenderChainKey advances a Group Sender Key chain and derives (iv, cipherKey).
func stepSenderChainKey(chainKey [32]byte) (nextChain, cipherKey [32]byte, iv [16]byte, err error) {
	seed := hmacSHA256(chainKey[:], []byte{0x01})
	nextChain = hmacSHA256(chainKey[:], []byte{0x02})
	derived, err := deriveHKDF(seed[:], nil, "WhisperGroup", 48)
	if err != nil {
		return
	}
	copy(iv[:], derived[0:16])
	copy(cipherKey[:], derived[16:48])
	return
}

func computeWhisperMAC(macKey [32]byte, senderIdentity, receiverIdentity [32]byte, serializedWithoutMAC []byte) [MACLen]byte {
	m := hmac.New(sha256.New, macKey[:])
	m.Write(encodeDJBPub(senderIdentity))
	m.Write(encodeDJBPub(receiverIdentity))
	m.Write(serializedWithoutMAC)
	sum := m.Sum(nil)
	var out [MACLen]byte
	copy(out[:], sum[:MACLen])
	return out
}

func aesCBCEncrypt(key [32]byte, iv [16]byte, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	padLen := aes.BlockSize - (len(plaintext) % aes.BlockSize)
	padded := make([]byte, len(plaintext)+padLen)
	copy(padded, plaintext)
	for i := len(plaintext); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv[:]).CryptBlocks(ct, padded)
	return ct, nil
}

func aesCBCDecrypt(key [32]byte, iv [16]byte, ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, ErrInvalidPadding
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	pt := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv[:]).CryptBlocks(pt, ciphertext)
	padLen := int(pt[len(pt)-1])
	if padLen == 0 || padLen > aes.BlockSize || padLen > len(pt) {
		return nil, ErrInvalidPadding
	}
	for i := len(pt) - padLen; i < len(pt); i++ {
		if pt[i] != byte(padLen) {
			return nil, ErrInvalidPadding
		}
	}
	return pt[:len(pt)-padLen], nil
}

// PadMessage applies WhatsApp's random-length E2E protobuf padding (1..16 bytes).
func PadMessage(plaintext []byte) []byte {
	var r [1]byte
	_, _ = rand.Read(r[:])
	padLen := int(r[0] & 0x0F)
	if padLen == 0 {
		padLen = 16
	}
	out := make([]byte, len(plaintext)+padLen)
	copy(out, plaintext)
	for i := len(plaintext); i < len(out); i++ {
		out[i] = byte(padLen)
	}
	return out
}

// UnpadMessage removes WhatsApp's E2E message padding after Signal decryption.
func UnpadMessage(padded []byte) ([]byte, error) {
	if len(padded) == 0 {
		return nil, ErrInvalidPadding
	}
	padLen := int(padded[len(padded)-1])
	if padLen == 0 || padLen > len(padded) {
		return nil, ErrInvalidPadding
	}
	return padded[:len(padded)-padLen], nil
}
