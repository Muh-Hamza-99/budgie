package wire

import (
	"encoding/binary"
	"errors"
	"io"
)

// Protobuf wire types.
const (
	WireVarint  = 0
	WireFixed64 = 1
	WireBytes   = 2
	WireFixed32 = 5
)

var (
	ErrTruncated   = io.ErrUnexpectedEOF
	ErrOverflow    = errors.New("wire: varint overflow")
	ErrInvalidWire = errors.New("wire: invalid wire type")
)

// AppendVarint appends a base-128 varint to b.
func AppendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

// AppendTag appends a protobuf field tag (num << 3 | typ).
func AppendTag(b []byte, num int32, typ int) []byte {
	return AppendVarint(b, uint64(num)<<3|uint64(typ))
}

func AppendUint32(b []byte, num int32, v uint32) []byte {
	b = AppendTag(b, num, WireVarint)
	return AppendVarint(b, uint64(v))
}

func AppendUint64(b []byte, num int32, v uint64) []byte {
	b = AppendTag(b, num, WireVarint)
	return AppendVarint(b, v)
}

func AppendInt64(b []byte, num int32, v int64) []byte {
	b = AppendTag(b, num, WireVarint)
	return AppendVarint(b, uint64(v))
}

func AppendBool(b []byte, num int32, v bool) []byte {
	b = AppendTag(b, num, WireVarint)
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

func AppendFixed32(b []byte, num int32, v uint32) []byte {
	b = AppendTag(b, num, WireFixed32)
	return binary.LittleEndian.AppendUint32(b, v)
}

func AppendBytes(b []byte, num int32, v []byte) []byte {
	b = AppendTag(b, num, WireBytes)
	b = AppendVarint(b, uint64(len(v)))
	return append(b, v...)
}

func AppendString(b []byte, num int32, s string) []byte {
	b = AppendTag(b, num, WireBytes)
	b = AppendVarint(b, uint64(len(s)))
	return append(b, s...)
}

// ConsumeVarint decodes a varint from b, returning value and bytes consumed.
func ConsumeVarint(b []byte) (uint64, int, error) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		v |= uint64(c&0x7F) << (7 * i)
		if c < 0x80 {
			return v, i + 1, nil
		}
	}
	if len(b) < 10 {
		return 0, 0, ErrTruncated
	}
	return 0, 0, ErrOverflow
}

// ConsumeTag decodes a field number and wire type.
func ConsumeTag(b []byte) (int32, int, int, error) {
	v, n, err := ConsumeVarint(b)
	if err != nil {
		return 0, 0, 0, err
	}
	num := int32(v >> 3)
	typ := int(v & 7)
	if num <= 0 {
		return 0, 0, 0, ErrInvalidWire
	}
	return num, typ, n, nil
}

// ConsumeBytes decodes a length-delimited byte slice (sub-slice of b).
func ConsumeBytes(b []byte) ([]byte, int, error) {
	l, n, err := ConsumeVarint(b)
	if err != nil {
		return nil, 0, err
	}
	end := n + int(l)
	if end < n || end > len(b) {
		return nil, 0, ErrTruncated
	}
	return b[n:end], end, nil
}

// ConsumeFixed32 decodes a little-endian 32-bit value.
func ConsumeFixed32(b []byte) (uint32, int, error) {
	if len(b) < 4 {
		return 0, 0, ErrTruncated
	}
	return binary.LittleEndian.Uint32(b[:4]), 4, nil
}

// ConsumeFixed64 decodes a little-endian 64-bit value.
func ConsumeFixed64(b []byte) (uint64, int, error) {
	if len(b) < 8 {
		return 0, 0, ErrTruncated
	}
	return binary.LittleEndian.Uint64(b[:8]), 8, nil
}

// SkipField skips an unknown field value of the given wire type.
func SkipField(b []byte, typ int) (int, error) {
	switch typ {
	case WireVarint:
		_, n, err := ConsumeVarint(b)
		return n, err
	case WireFixed64:
		_, n, err := ConsumeFixed64(b)
		return n, err
	case WireBytes:
		_, n, err := ConsumeBytes(b)
		return n, err
	case WireFixed32:
		_, n, err := ConsumeFixed32(b)
		return n, err
	default:
		return 0, ErrInvalidWire
	}
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
