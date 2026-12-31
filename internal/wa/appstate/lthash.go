package appstate

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"

	"budgie/internal/wa/wire"
)

const LTHashSize = 128

var (
	ltHashInfo       = []byte("WhatsApp Patch Integrity")
	mutationKeysInfo = []byte("WhatsApp Mutation Keys")

	ErrMACMismatch = errors.New("appstate: MAC verification failed")
)

// LTHashSubtractThenAdd performs WhatsApp's 128-byte pointwise uint16 LTHash update.
func LTHashSubtractThenAdd(base []byte, subtract, add [][]byte) []byte {
	out := make([]byte, LTHashSize)
	copy(out, base)
	for _, item := range subtract {
		applyLTHash(out, item, true)
	}
	for _, item := range add {
		applyLTHash(out, item, false)
	}
	return out
}

func applyLTHash(acc, item []byte, subtract bool) {
	r := hkdf.New(sha256.New, item, nil, ltHashInfo)
	var expanded [LTHashSize]byte
	_, _ = io.ReadFull(r, expanded[:])
	for i := 0; i < LTHashSize; i += 2 {
		x := binary.LittleEndian.Uint16(acc[i : i+2])
		y := binary.LittleEndian.Uint16(expanded[i : i+2])
		if subtract {
			binary.LittleEndian.PutUint16(acc[i:i+2], x-y)
		} else {
			binary.LittleEndian.PutUint16(acc[i:i+2], x+y)
		}
	}
}

// ExpandedKeys holds the 5 32-byte keys derived from an AppStateSyncKey.
type ExpandedKeys struct {
	IndexKey       [32]byte
	ValueEncKey    [32]byte
	ValueMACKey    [32]byte
	SnapshotMACKey [32]byte
	PatchMACKey    [32]byte
}

func ExpandKeys(keyData []byte) (ExpandedKeys, error) {
	var ek ExpandedKeys
	r := hkdf.New(sha256.New, keyData, nil, mutationKeysInfo)
	var buf [160]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return ek, err
	}
	copy(ek.IndexKey[:], buf[0:32])
	copy(ek.ValueEncKey[:], buf[32:64])
	copy(ek.ValueMACKey[:], buf[64:96])
	copy(ek.SnapshotMACKey[:], buf[96:128])
	copy(ek.PatchMACKey[:], buf[128:160])
	return ek, nil
}

// DecodedMutation holds the parsed index and action fields from an App State mutation.
type DecodedMutation struct {
	Operation uint32
	Index     []string // e.g. ["pin_v1", "15551234567@s.whatsapp.net"]
	ValueMAC  []byte
	RawValue  []byte
	Timestamp int64
	Pinned    *bool
	Muted     *bool
	MuteEndTS int64
	Archived  *bool
	MarkRead  *bool
	FullName  string
}

// ComputeValueMAC computes the 32-byte SHA-512-truncated MAC over a SyncdValue blob.
func ComputeValueMAC(op uint32, valueBlob, keyID []byte, valueMACKey [32]byte) [32]byte {
	associated := make([]byte, 0, 1+len(keyID))
	associated = append(associated, byte(op+1))
	associated = append(associated, keyID...)

	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(associated)))

	h := hmac.New(sha512.New, valueMACKey[:])
	h.Write(associated)
	h.Write(valueBlob)
	h.Write(lenBuf[:])
	var out [32]byte
	copy(out[:], h.Sum(nil)[:32])
	return out
}

// DecryptMutation verifies the SyncdMutation MAC and decrypts its SyncActionData.
func DecryptMutation(keyData []byte, mut wire.SyncdMutation) (DecodedMutation, error) {
	ek, err := ExpandKeys(keyData)
	if err != nil {
		return DecodedMutation{}, err
	}
	blob := mut.Record.Value
	if len(blob) < aes.BlockSize+32 {
		return DecodedMutation{}, fmt.Errorf("appstate: value blob too short (%d)", len(blob))
	}
	ivAndCT := blob[:len(blob)-32]
	gotMAC := blob[len(blob)-32:]
	expectedMAC := ComputeValueMAC(mut.Operation, ivAndCT, mut.Record.KeyID, ek.ValueMACKey)
	if !hmac.Equal(expectedMAC[:], gotMAC) {
		return DecodedMutation{}, ErrMACMismatch
	}

	iv := ivAndCT[:aes.BlockSize]
	ct := ivAndCT[aes.BlockSize:]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return DecodedMutation{}, fmt.Errorf("appstate: invalid ciphertext length")
	}
	block, err := aes.NewCipher(ek.ValueEncKey[:])
	if err != nil {
		return DecodedMutation{}, err
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	padLen := int(pt[len(pt)-1])
	if padLen == 0 || padLen > aes.BlockSize || padLen > len(pt) {
		return DecodedMutation{}, fmt.Errorf("appstate: bad pkcs7 padding")
	}
	pt = pt[:len(pt)-padLen]

	sad, err := wire.UnmarshalSyncActionData(pt)
	if err != nil {
		return DecodedMutation{}, err
	}

	// Verify index MAC matches HMAC-SHA256(indexKey, sad.Index).
	if len(mut.Record.IndexMAC) > 0 {
		ih := hmac.New(sha256.New, ek.IndexKey[:])
		ih.Write(sad.Index)
		if !hmac.Equal(ih.Sum(nil), mut.Record.IndexMAC) {
			return DecodedMutation{}, ErrMACMismatch
		}
	}

	var idx []string
	_ = json.Unmarshal(sad.Index, &idx)

	dm := DecodedMutation{
		Operation: mut.Operation,
		Index:     idx,
		ValueMAC:  gotMAC,
		RawValue:  sad.Value,
	}
	parseSyncActionValue(&dm, sad.Value)
	return dm, nil
}

// parseSyncActionValue decodes common SyncActionValue fields (timestamp, contact, mute, pin, archive, markChatAsRead).
func parseSyncActionValue(dm *DecodedMutation, b []byte) {
	for len(b) > 0 {
		num, typ, n, err := wire.ConsumeTag(b)
		if err != nil {
			return
		}
		b = b[n:]
		switch {
		case num == 1 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(b)
			if err != nil {
				return
			}
			dm.Timestamp = int64(v)
			b = b[n:]
		case num == 3 && typ == wire.WireBytes: // ContactAction { fullName = 1 }
			raw, n, err := wire.ConsumeBytes(b)
			if err != nil {
				return
			}
			b = b[n:]
			dm.FullName = readFirstString(raw, 1)
		case num == 4 && typ == wire.WireBytes: // MuteAction { muted = 1, muteEndTimestamp = 2 }
			raw, n, err := wire.ConsumeBytes(b)
			if err != nil {
				return
			}
			b = b[n:]
			muted, endTS := readMuteAction(raw)
			dm.Muted = &muted
			dm.MuteEndTS = endTS
		case num == 5 && typ == wire.WireBytes: // PinAction { pinned = 1 }
			raw, n, err := wire.ConsumeBytes(b)
			if err != nil {
				return
			}
			b = b[n:]
			pinned := readFirstBool(raw, 1)
			dm.Pinned = &pinned
		case num == 17 && typ == wire.WireBytes: // ArchiveChatAction { archived = 1 }
			raw, n, err := wire.ConsumeBytes(b)
			if err != nil {
				return
			}
			b = b[n:]
			arch := readFirstBool(raw, 1)
			dm.Archived = &arch
		case num == 20 && typ == wire.WireBytes: // MarkChatAsReadAction { read = 1 }
			raw, n, err := wire.ConsumeBytes(b)
			if err != nil {
				return
			}
			b = b[n:]
			read := readFirstBool(raw, 1)
			dm.MarkRead = &read
		default:
			n, err := wire.SkipField(b, typ)
			if err != nil {
				return
			}
			b = b[n:]
		}
	}
}

func readFirstString(b []byte, field int32) string {
	for len(b) > 0 {
		num, typ, n, err := wire.ConsumeTag(b)
		if err != nil {
			return ""
		}
		b = b[n:]
		if num == field && typ == wire.WireBytes {
			raw, _, err := wire.ConsumeBytes(b)
			if err == nil {
				return string(raw)
			}
			return ""
		}
		n, err = wire.SkipField(b, typ)
		if err != nil {
			return ""
		}
		b = b[n:]
	}
	return ""
}

func readFirstBool(b []byte, field int32) bool {
	for len(b) > 0 {
		num, typ, n, err := wire.ConsumeTag(b)
		if err != nil {
			return false
		}
		b = b[n:]
		if num == field && typ == wire.WireVarint {
			v, _, err := wire.ConsumeVarint(b)
			return err == nil && v != 0
		}
		n, err = wire.SkipField(b, typ)
		if err != nil {
			return false
		}
		b = b[n:]
	}
	return false
}

func readMuteAction(b []byte) (bool, int64) {
	var muted bool
	var endTS int64
	for len(b) > 0 {
		num, typ, n, err := wire.ConsumeTag(b)
		if err != nil {
			return muted, endTS
		}
		b = b[n:]
		switch {
		case num == 1 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(b)
			if err != nil {
				return muted, endTS
			}
			muted = v != 0
			b = b[n:]
		case num == 2 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(b)
			if err != nil {
				return muted, endTS
			}
			endTS = int64(v)
			b = b[n:]
		default:
			n, err := wire.SkipField(b, typ)
			if err != nil {
				return muted, endTS
			}
			b = b[n:]
		}
	}
	return muted, endTS
}
