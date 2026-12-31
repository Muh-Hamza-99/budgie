package media

import (
	"bufio"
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

// MediaType identifies the WhatsApp HKDF info string for a given attachment class.
type MediaType string

const (
	MediaImage    MediaType = "WhatsApp Image Keys"
	MediaVideo    MediaType = "WhatsApp Video Keys"
	MediaAudio    MediaType = "WhatsApp Audio Keys"
	MediaDocument MediaType = "WhatsApp Document Keys"
	MediaHistory  MediaType = "WhatsApp History Keys"
	MediaAppState MediaType = "WhatsApp App State Keys"
)

// MMSType returns the URL path segment used by WhatsApp MMS upload/download endpoints.
func (m MediaType) MMSType() string {
	switch m {
	case MediaImage:
		return "image"
	case MediaVideo:
		return "video"
	case MediaAudio:
		return "audio"
	case MediaDocument:
		return "document"
	case MediaHistory:
		return "md-msg-hist"
	case MediaAppState:
		return "md-app-state"
	default:
		return "document"
	}
}

var (
	ErrHMACMismatch      = errors.New("media: HMAC verification failed")
	ErrFileHashMismatch  = errors.New("media: plaintext SHA-256 mismatch")
	ErrEncHashMismatch   = errors.New("media: encrypted SHA-256 mismatch")
	ErrCorruptCiphertext = errors.New("media: corrupt ciphertext length")
)

// EncryptResult holds cryptographic metadata required for WhatsApp upload & E2E protobufs.
type EncryptResult struct {
	MediaKey      []byte
	FileSHA256    []byte
	FileEncSHA256 []byte
	PlainLength   uint64
	EncLength     uint64
}

// DeriveKeys expands a 32-byte WhatsApp mediaKey into IV (16), cipherKey (32), and macKey (32).
func DeriveKeys(mediaKey []byte, mediaType MediaType) (iv [16]byte, cipherKey, macKey [32]byte, err error) {
	r := hkdf.New(sha256.New, mediaKey, nil, []byte(mediaType))
	var expanded [112]byte
	if _, err = io.ReadFull(r, expanded[:]); err != nil {
		return
	}
	copy(iv[:], expanded[0:16])
	copy(cipherKey[:], expanded[16:48])
	copy(macKey[:], expanded[48:80])
	return
}

// EncryptStream encrypts src to dst in constant memory using WhatsApp's AES-256-CBC + 10-byte HMAC format.
func EncryptStream(src io.Reader, dst io.Writer, mediaType MediaType) (EncryptResult, error) {
	mediaKey := make([]byte, 32)
	if _, err := rand.Read(mediaKey); err != nil {
		return EncryptResult{}, err
	}
	return EncryptStreamWithKey(src, dst, mediaKey, mediaType)
}

// EncryptStreamWithKey encrypts src to dst using a caller-supplied 32-byte mediaKey.
func EncryptStreamWithKey(src io.Reader, dst io.Writer, mediaKey []byte, mediaType MediaType) (EncryptResult, error) {
	iv, cipherKey, macKey, err := DeriveKeys(mediaKey, mediaType)
	if err != nil {
		return EncryptResult{}, err
	}
	block, err := aes.NewCipher(cipherKey[:])
	if err != nil {
		return EncryptResult{}, err
	}
	cbc := cipher.NewCBCEncrypter(block, iv[:])

	plainHash := sha256.New()
	encHash := sha256.New()
	mac := hmac.New(sha256.New, macKey[:])
	mac.Write(iv[:])

	const chunkSize = 32 * 1024 // multiple of aes.BlockSize (16)
	inBuf := make([]byte, chunkSize)
	outBuf := make([]byte, chunkSize)
	carry := make([]byte, 0, aes.BlockSize)

	var plainLen, encLen uint64
	bw := bufio.NewWriterSize(dst, chunkSize)

	writeCipher := func(ct []byte) error {
		mac.Write(ct)
		encHash.Write(ct)
		encLen += uint64(len(ct))
		_, err := bw.Write(ct)
		return err
	}

	for {
		n, rerr := src.Read(inBuf)
		if n > 0 {
			plainLen += uint64(n)
			plainHash.Write(inBuf[:n])

			data := inBuf[:n]
			if len(carry) > 0 {
				need := aes.BlockSize - len(carry)
				if len(data) < need {
					carry = append(carry, data...)
					data = nil
				} else {
					carry = append(carry, data[:need]...)
					data = data[need:]
					var blk [aes.BlockSize]byte
					cbc.CryptBlocks(blk[:], carry)
					if err := writeCipher(blk[:]); err != nil {
						return EncryptResult{}, err
					}
					carry = carry[:0]
				}
			}

			full := (len(data) / aes.BlockSize) * aes.BlockSize
			if full > 0 {
				cbc.CryptBlocks(outBuf[:full], data[:full])
				if err := writeCipher(outBuf[:full]); err != nil {
					return EncryptResult{}, err
				}
			}
			if rem := len(data) - full; rem > 0 {
				carry = append(carry[:0], data[full:]...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return EncryptResult{}, rerr
		}
	}

	// PKCS#7 final block.
	padLen := aes.BlockSize - len(carry)
	var finalBlock [aes.BlockSize]byte
	copy(finalBlock[:], carry)
	for i := len(carry); i < aes.BlockSize; i++ {
		finalBlock[i] = byte(padLen)
	}
	var finalCT [aes.BlockSize]byte
	cbc.CryptBlocks(finalCT[:], finalBlock[:])
	if err := writeCipher(finalCT[:]); err != nil {
		return EncryptResult{}, err
	}

	// Append 10-byte truncated HMAC.
	macTag := mac.Sum(nil)[:10]
	encHash.Write(macTag)
	encLen += 10
	if _, err := bw.Write(macTag); err != nil {
		return EncryptResult{}, err
	}
	if err := bw.Flush(); err != nil {
		return EncryptResult{}, err
	}

	return EncryptResult{
		MediaKey:      append([]byte(nil), mediaKey...),
		FileSHA256:    plainHash.Sum(nil),
		FileEncSHA256: encHash.Sum(nil),
		PlainLength:   plainLen,
		EncLength:     encLen,
	}, nil
}

// DecryptStream decrypts a WhatsApp encrypted stream (ciphertext || 10-byte MAC) to dst in constant memory,
// verifying encrypted SHA-256, 10-byte HMAC, and plaintext SHA-256.
func DecryptStream(src io.Reader, dst io.Writer, mediaKey []byte, mediaType MediaType, expectedFileSHA256, expectedEncSHA256 []byte) (uint64, error) {
	iv, cipherKey, macKey, err := DeriveKeys(mediaKey, mediaType)
	if err != nil {
		return 0, err
	}
	block, err := aes.NewCipher(cipherKey[:])
	if err != nil {
		return 0, err
	}
	cbc := cipher.NewCBCDecrypter(block, iv[:])

	encHash := sha256.New()
	plainHash := sha256.New()
	mac := hmac.New(sha256.New, macKey[:])
	mac.Write(iv[:])

	const (
		macSize   = 10
		chunkSize = 32 * 1024
	)
	// Maintain a trailing window of at least (aes.BlockSize + macSize) = 26 bytes so we always
	// hold back the final ciphertext block + 10-byte MAC until EOF.
	const holdBack = aes.BlockSize + macSize

	buf := make([]byte, 0, chunkSize+holdBack)
	tmp := make([]byte, chunkSize)
	ptBuf := make([]byte, chunkSize)
	bw := bufio.NewWriterSize(dst, chunkSize)
	var plainLen uint64

	for {
		n, rerr := src.Read(tmp)
		if n > 0 {
			encHash.Write(tmp[:n])
			buf = append(buf, tmp[:n]...)
			if len(buf) > holdBack {
				avail := len(buf) - holdBack
				full := (avail / aes.BlockSize) * aes.BlockSize
				if full > 0 {
					ct := buf[:full]
					mac.Write(ct)
					if len(ptBuf) < full {
						ptBuf = make([]byte, full)
					}
					cbc.CryptBlocks(ptBuf[:full], ct)
					plainHash.Write(ptBuf[:full])
					if _, err := bw.Write(ptBuf[:full]); err != nil {
						return 0, err
					}
					plainLen += uint64(full)
					copy(buf, buf[full:])
					buf = buf[:len(buf)-full]
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return 0, rerr
		}
	}

	if len(buf) < holdBack {
		return 0, ErrCorruptCiphertext
	}
	ctTail := buf[:len(buf)-macSize]
	gotMAC := buf[len(buf)-macSize:]
	if len(ctTail)%aes.BlockSize != 0 {
		return 0, ErrCorruptCiphertext
	}

	// Verify encrypted SHA-256 if provided.
	if len(expectedEncSHA256) > 0 && !hmac.Equal(encHash.Sum(nil), expectedEncSHA256) {
		return 0, ErrEncHashMismatch
	}

	// Verify 10-byte HMAC.
	mac.Write(ctTail)
	if !hmac.Equal(mac.Sum(nil)[:macSize], gotMAC) {
		return 0, ErrHMACMismatch
	}

	// Decrypt final block(s) and strip PKCS#7 padding.
	tailPT := make([]byte, len(ctTail))
	cbc.CryptBlocks(tailPT, ctTail)
	padLen := int(tailPT[len(tailPT)-1])
	if padLen == 0 || padLen > aes.BlockSize || padLen > len(tailPT) {
		return 0, fmt.Errorf("%w: bad pkcs7 pad %d", ErrCorruptCiphertext, padLen)
	}
	for i := len(tailPT) - padLen; i < len(tailPT); i++ {
		if tailPT[i] != byte(padLen) {
			return 0, ErrCorruptCiphertext
		}
	}
	tailUnpadded := tailPT[:len(tailPT)-padLen]
	plainHash.Write(tailUnpadded)
	if _, err := bw.Write(tailUnpadded); err != nil {
		return 0, err
	}
	plainLen += uint64(len(tailUnpadded))
	if err := bw.Flush(); err != nil {
		return 0, err
	}

	if len(expectedFileSHA256) > 0 && !hmac.Equal(plainHash.Sum(nil), expectedFileSHA256) {
		return 0, ErrFileHashMismatch
	}
	return plainLen, nil
}
