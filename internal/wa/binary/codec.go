package binary

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"

	"budgie/internal/wa/types"
)

var (
	ErrInvalidNode    = errors.New("binary xml: invalid node")
	ErrInvalidToken   = errors.New("binary xml: invalid token")
	ErrInvalidJID     = errors.New("binary xml: invalid jid")
	ErrNonStringKey   = errors.New("binary xml: non-string attribute key")
	ErrInvalidType    = errors.New("binary xml: unsupported value type")
	ErrEmptyPayload   = errors.New("binary xml: empty payload")
)

var encPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 512)
		return &b
	},
}

// Marshal encodes a WhatsApp stanza Node with the leading 0x00 uncompressed flag byte.
func Marshal(n Node) ([]byte, error) {
	bp := encPool.Get().(*[]byte)
	buf := (*bp)[:0]
	buf = append(buf, 0) // Leading flag byte (0 = uncompressed).
	enc := encoder{buf: buf}
	if err := enc.writeNode(n); err != nil {
		*bp = enc.buf[:0]
		encPool.Put(bp)
		return nil, err
	}
	out := make([]byte, len(enc.buf))
	copy(out, enc.buf)
	if cap(enc.buf) <= 64<<10 {
		*bp = enc.buf[:0]
		encPool.Put(bp)
	}
	return out, nil
}

// Unmarshal unpacks (de-zlib if bit 1 is set) and decodes a WhatsApp Binary XML frame.
func Unmarshal(frame []byte) (*Node, error) {
	if len(frame) < 2 {
		return nil, ErrEmptyPayload
	}
	flag, payload := frame[0], frame[1:]
	if flag&0x02 != 0 {
		zr, err := zlib.NewReader(bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("binary xml zlib init: %w", err)
		}
		defer zr.Close()
		payload, err = io.ReadAll(zr)
		if err != nil {
			return nil, fmt.Errorf("binary xml zlib read: %w", err)
		}
	}
	dec := decoder{data: payload}
	return dec.readNode()
}

// --- Encoder ---

type encoder struct {
	buf []byte
}

func (e *encoder) pushByte(b byte)   { e.buf = append(e.buf, b) }
func (e *encoder) pushBytes(b []byte) { e.buf = append(e.buf, b...) }

func (e *encoder) pushInt16(v int) {
	e.buf = append(e.buf, byte(v>>8), byte(v))
}

func (e *encoder) pushInt20(v int) {
	e.buf = append(e.buf, byte((v>>16)&0x0F), byte(v>>8), byte(v))
}

func (e *encoder) pushInt32(v int) {
	e.buf = append(e.buf, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func (e *encoder) writeByteLength(length int) error {
	switch {
	case length < 256:
		e.pushByte(TagBinary8)
		e.pushByte(byte(length))
	case length < (1 << 20):
		e.pushByte(TagBinary20)
		e.pushInt20(length)
	case length < math.MaxInt32:
		e.pushByte(TagBinary32)
		e.pushInt32(length)
	default:
		return fmt.Errorf("binary xml length too large: %d", length)
	}
	return nil
}

func (e *encoder) writeListStart(n int) {
	switch {
	case n == 0:
		e.pushByte(TagListEmpty)
	case n < 256:
		e.pushByte(TagList8)
		e.pushByte(byte(n))
	default:
		e.pushByte(TagList16)
		e.pushInt16(n)
	}
}

func (e *encoder) writeNode(n Node) error {
	if n.Tag == "0" {
		e.pushByte(TagList8)
		e.pushByte(TagListEmpty)
		return nil
	}
	attrCount := 0
	for _, v := range n.Attrs {
		if v != nil && v != "" {
			attrCount++
		}
	}
	hasContent := 0
	if n.Content != nil {
		hasContent = 1
	}
	e.writeListStart(2*attrCount + 1 + hasContent)
	if err := e.writeString(n.Tag); err != nil {
		return err
	}
	for k, v := range n.Attrs {
		if v == nil || v == "" {
			continue
		}
		if err := e.writeString(k); err != nil {
			return err
		}
		if err := e.writeValue(v); err != nil {
			return err
		}
	}
	if n.Content != nil {
		return e.writeValue(n.Content)
	}
	return nil
}

func (e *encoder) writeValue(v any) error {
	switch val := v.(type) {
	case nil:
		e.pushByte(TagListEmpty)
	case types.JID:
		return e.writeJID(val)
	case string:
		return e.writeString(val)
	case int:
		return e.writeString(strconv.Itoa(val))
	case int32:
		return e.writeString(strconv.FormatInt(int64(val), 10))
	case int64:
		return e.writeString(strconv.FormatInt(val, 10))
	case uint:
		return e.writeString(strconv.FormatUint(uint64(val), 10))
	case uint32:
		return e.writeString(strconv.FormatUint(uint64(val), 10))
	case uint64:
		return e.writeString(strconv.FormatUint(val, 10))
	case bool:
		return e.writeString(strconv.FormatBool(val))
	case []byte:
		if err := e.writeByteLength(len(val)); err != nil {
			return err
		}
		e.pushBytes(val)
	case []Node:
		e.writeListStart(len(val))
		for _, child := range val {
			if err := e.writeNode(child); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%w: %T", ErrInvalidType, v)
	}
	return nil
}

func (e *encoder) writeString(s string) error {
	if idx, ok := singleTokenIndex[s]; ok {
		e.pushByte(idx)
		return nil
	}
	if loc, ok := doubleTokenIndex[s]; ok {
		e.pushByte(TagDictionary0 + loc.dict)
		e.pushByte(loc.idx)
		return nil
	}
	if isPackableNibble(s) {
		e.writePacked(s, TagNibble8)
		return nil
	}
	if isPackableHex(s) {
		e.writePacked(s, TagHex8)
		return nil
	}
	if err := e.writeByteLength(len(s)); err != nil {
		return err
	}
	e.buf = append(e.buf, s...)
	return nil
}

func (e *encoder) writeJID(j types.JID) error {
	if ((j.Server == types.DefaultUserServer || j.Server == types.HiddenUserServer) && j.Device > 0) ||
		j.Server == types.HostedServer || j.Server == types.HostedLIDServer {
		e.pushByte(TagADJID)
		e.pushByte(j.ActualAgent())
		e.pushByte(byte(j.Device))
		return e.writeString(j.User)
	}
	if j.Server == types.MessengerServer {
		e.pushByte(TagFBJID)
		if err := e.writeString(j.User); err != nil {
			return err
		}
		e.pushInt16(int(j.Device))
		return e.writeString(j.Server)
	}
	if j.Server == types.InteropServer {
		e.pushByte(TagInteropJID)
		if err := e.writeString(j.User); err != nil {
			return err
		}
		e.pushInt16(int(j.Device))
		e.pushInt16(int(j.Integrator))
		return e.writeString(j.Server)
	}
	e.pushByte(TagJIDPair)
	if j.User == "" {
		e.pushByte(TagListEmpty)
	} else if err := e.writeString(j.User); err != nil {
		return err
	}
	return e.writeString(j.Server)
}

func (e *encoder) writePacked(s string, tag byte) {
	e.pushByte(tag)
	rounded := byte((len(s) + 1) / 2)
	if len(s)%2 != 0 {
		rounded |= 0x80
	}
	e.pushByte(rounded)

	pack := packNibble
	if tag == TagHex8 {
		pack = packHex
	}
	for i := 0; i < len(s)/2; i++ {
		e.pushByte((pack(s[2*i]) << 4) | pack(s[2*i+1]))
	}
	if len(s)%2 != 0 {
		e.pushByte((pack(s[len(s)-1]) << 4) | pack(0))
	}
}

func isPackableNibble(s string) bool {
	if len(s) == 0 || len(s) > packedMax {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9') && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func isPackableHex(s string) bool {
	if len(s) == 0 || len(s) > packedMax {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9') && !(c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func packNibble(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c == '-':
		return 10
	case c == '.':
		return 11
	default:
		return 15
	}
}

func packHex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'A' && c <= 'F':
		return 10 + (c - 'A')
	default:
		return 15
	}
}

// --- Decoder ---

type decoder struct {
	data []byte
	pos  int
}

func (d *decoder) need(n int) error {
	if d.pos+n > len(d.data) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (d *decoder) readByte() (byte, error) {
	if err := d.need(1); err != nil {
		return 0, err
	}
	b := d.data[d.pos]
	d.pos++
	return b, nil
}

func (d *decoder) readInt16() (int, error) {
	if err := d.need(2); err != nil {
		return 0, err
	}
	v := (int(d.data[d.pos]) << 8) | int(d.data[d.pos+1])
	d.pos += 2
	return v, nil
}

func (d *decoder) readInt20() (int, error) {
	if err := d.need(3); err != nil {
		return 0, err
	}
	v := ((int(d.data[d.pos]) & 0x0F) << 16) | (int(d.data[d.pos+1]) << 8) | int(d.data[d.pos+2])
	d.pos += 3
	return v, nil
}

func (d *decoder) readInt32() (int, error) {
	if err := d.need(4); err != nil {
		return 0, err
	}
	v := (int(d.data[d.pos]) << 24) | (int(d.data[d.pos+1]) << 16) | (int(d.data[d.pos+2]) << 8) | int(d.data[d.pos+3])
	d.pos += 4
	return v, nil
}

func (d *decoder) readRaw(n int) ([]byte, error) {
	if n < 0 || d.need(n) != nil {
		return nil, io.ErrUnexpectedEOF
	}
	out := make([]byte, n)
	copy(out, d.data[d.pos:d.pos+n])
	d.pos += n
	return out, nil
}

func (d *decoder) readListSize(tag byte) (int, error) {
	switch tag {
	case TagListEmpty:
		return 0, nil
	case TagList8:
		b, err := d.readByte()
		return int(b), err
	case TagList16:
		return d.readInt16()
	default:
		return 0, fmt.Errorf("unexpected list tag %d at %d", tag, d.pos)
	}
}

func (d *decoder) readNode() (*Node, error) {
	listTag, err := d.readByte()
	if err != nil {
		return nil, err
	}
	listSize, err := d.readListSize(listTag)
	if err != nil {
		return nil, err
	}
	rawTag, err := d.readValue(true)
	if err != nil {
		return nil, err
	}
	tagStr, _ := rawTag.(string)
	if listSize == 0 || tagStr == "" {
		return nil, ErrInvalidNode
	}

	attrPairs := (listSize - 1) >> 1
	var attrs Attrs
	if attrPairs > 0 {
		attrs = make(Attrs, attrPairs)
		for range attrPairs {
			kRaw, err := d.readValue(true)
			if err != nil {
				return nil, err
			}
			k, ok := kRaw.(string)
			if !ok {
				return nil, fmt.Errorf("%w: %T", ErrNonStringKey, kRaw)
			}
			v, err := d.readValue(true)
			if err != nil {
				return nil, err
			}
			attrs[k] = v
		}
	}

	node := &Node{Tag: tagStr, Attrs: attrs}
	if listSize%2 == 0 {
		node.Content, err = d.readValue(false)
		if err != nil {
			return nil, err
		}
	}
	return node, nil
}

func (d *decoder) readValue(asString bool) (any, error) {
	tag, err := d.readByte()
	if err != nil {
		return nil, err
	}
	switch tag {
	case TagListEmpty:
		return nil, nil
	case TagList8, TagList16:
		n, err := d.readListSize(tag)
		if err != nil {
			return nil, err
		}
		children := make([]Node, n)
		for i := range n {
			c, err := d.readNode()
			if err != nil {
				return nil, err
			}
			children[i] = *c
		}
		return children, nil
	case TagBinary8:
		n, err := d.readByte()
		if err != nil {
			return nil, err
		}
		return d.readBytesOrString(int(n), asString)
	case TagBinary20:
		n, err := d.readInt20()
		if err != nil {
			return nil, err
		}
		return d.readBytesOrString(n, asString)
	case TagBinary32:
		n, err := d.readInt32()
		if err != nil {
			return nil, err
		}
		return d.readBytesOrString(n, asString)
	case TagDictionary0, TagDictionary1, TagDictionary2, TagDictionary3:
		idx, err := d.readByte()
		if err != nil {
			return nil, err
		}
		return getDoubleToken(int(tag-TagDictionary0), int(idx))
	case TagJIDPair:
		user, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		server, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		srvStr, ok := server.(string)
		if !ok || srvStr == "" {
			return nil, ErrInvalidJID
		}
		if user == nil {
			return types.NewJID("", srvStr), nil
		}
		userStr, ok := user.(string)
		if !ok {
			return nil, ErrInvalidJID
		}
		return types.NewJID(userStr, srvStr), nil
	case TagADJID:
		agent, err := d.readByte()
		if err != nil {
			return nil, err
		}
		device, err := d.readByte()
		if err != nil {
			return nil, err
		}
		user, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		userStr, ok := user.(string)
		if !ok {
			return nil, ErrInvalidJID
		}
		return types.NewADJID(userStr, agent, device), nil
	case TagFBJID:
		user, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		device, err := d.readInt16()
		if err != nil {
			return nil, err
		}
		server, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		userStr, ok1 := user.(string)
		srvStr, ok2 := server.(string)
		if !ok1 || !ok2 || srvStr != types.MessengerServer {
			return nil, ErrInvalidJID
		}
		return types.JID{User: userStr, Device: uint16(device), Server: srvStr}, nil
	case TagInteropJID:
		user, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		device, err := d.readInt16()
		if err != nil {
			return nil, err
		}
		integrator, err := d.readInt16()
		if err != nil {
			return nil, err
		}
		server, err := d.readValue(true)
		if err != nil {
			return nil, err
		}
		userStr, ok1 := user.(string)
		srvStr, ok2 := server.(string)
		if !ok1 || !ok2 || srvStr != types.InteropServer {
			return nil, ErrInvalidJID
		}
		return types.JID{User: userStr, Device: uint16(device), Integrator: uint16(integrator), Server: srvStr}, nil
	case TagNibble8, TagHex8:
		return d.readPacked(tag)
	default:
		if int(tag) >= 1 && int(tag) < len(SingleByteTokens) {
			return SingleByteTokens[tag], nil
		}
		return nil, fmt.Errorf("%w: %d at %d", ErrInvalidToken, tag, d.pos)
	}
}

func (d *decoder) readBytesOrString(n int, asString bool) (any, error) {
	raw, err := d.readRaw(n)
	if err != nil {
		return nil, err
	}
	if asString {
		return string(raw), nil
	}
	return raw, nil
}

func (d *decoder) readPacked(tag byte) (string, error) {
	header, err := d.readByte()
	if err != nil {
		return "", err
	}
	count := int(header & 0x7F)
	var sb strings.Builder
	sb.Grow(count * 2)
	for range count {
		b, err := d.readByte()
		if err != nil {
			return "", err
		}
		hi, err := unpackChar(tag, (b&0xF0)>>4)
		if err != nil {
			return "", err
		}
		lo, err := unpackChar(tag, b&0x0F)
		if err != nil {
			return "", err
		}
		sb.WriteByte(hi)
		sb.WriteByte(lo)
	}
	out := sb.String()
	if header&0x80 != 0 && len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out, nil
}

func unpackChar(tag, v byte) (byte, error) {
	if tag == TagNibble8 {
		switch {
		case v < 10:
			return '0' + v, nil
		case v == 10:
			return '-', nil
		case v == 11:
			return '.', nil
		case v == 12:
			return ':', nil
		case v == 15:
			return 0, nil
		default:
			return 0, fmt.Errorf("invalid nibble value %d", v)
		}
	}
	switch {
	case v < 10:
		return '0' + v, nil
	case v < 16:
		return 'A' + (v - 10), nil
	default:
		return 0, fmt.Errorf("invalid hex value %d", v)
	}
}
