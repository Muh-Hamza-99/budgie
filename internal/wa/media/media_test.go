package media

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func TestEncryptDecryptStreamRoundTripSizes(t *testing.T) {
	sizes := []int{0, 1, 15, 16, 17, 1024, 65537, 2 * 1024 * 1024}
	for _, sz := range sizes {
		plain := make([]byte, sz)
		_, _ = rand.Read(plain)

		var encBuf bytes.Buffer
		res, err := EncryptStream(bytes.NewReader(plain), &encBuf, MediaImage)
		if err != nil {
			t.Fatalf("size=%d EncryptStream: %v", sz, err)
		}
		if res.PlainLength != uint64(sz) {
			t.Fatalf("size=%d PlainLength=%d", sz, res.PlainLength)
		}

		var decBuf bytes.Buffer
		n, err := DecryptStream(bytes.NewReader(encBuf.Bytes()), &decBuf, res.MediaKey, MediaImage, res.FileSHA256, res.FileEncSHA256)
		if err != nil {
			t.Fatalf("size=%d DecryptStream: %v", sz, err)
		}
		if n != uint64(sz) || !bytes.Equal(decBuf.Bytes(), plain) {
			t.Fatalf("size=%d decrypted content mismatch", sz)
		}
	}
}

func TestDecryptStreamRejectsTampering(t *testing.T) {
	plain := []byte("confidential pdf attachment payload")
	var encBuf bytes.Buffer
	res, err := EncryptStream(bytes.NewReader(plain), &encBuf, MediaDocument)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(encBuf.Bytes())
	tampered[5] ^= 0xFF

	var out bytes.Buffer
	if _, err := DecryptStream(bytes.NewReader(tampered), &out, res.MediaKey, MediaDocument, res.FileSHA256, nil); !errors.Is(err, ErrHMACMismatch) {
		t.Fatalf("expected ErrHMACMismatch, got %v", err)
	}
}
