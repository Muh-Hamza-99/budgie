package signal

import (
	"fmt"

	"budgie/internal/wa/wire"
)

// WhisperMessage is a Signal v3 1:1 Double Ratchet message ("msg").
type WhisperMessage struct {
	RatchetKey      [32]byte // field 1 (33 bytes on wire with 0x05 prefix)
	Counter         uint32   // field 2
	PreviousCounter uint32   // field 3
	Ciphertext      []byte   // field 4
	MAC             [MACLen]byte
	RawWithoutMAC   []byte
}

func (m *WhisperMessage) MarshalWithoutMAC() []byte {
	var proto []byte
	proto = wire.AppendBytes(proto, 1, encodeDJBPub(m.RatchetKey))
	proto = wire.AppendUint32(proto, 2, m.Counter)
	proto = wire.AppendUint32(proto, 3, m.PreviousCounter)
	proto = wire.AppendBytes(proto, 4, m.Ciphertext)
	out := make([]byte, 1+len(proto))
	out[0] = VersionByte
	copy(out[1:], proto)
	return out
}

func UnmarshalWhisperMessage(raw []byte) (*WhisperMessage, error) {
	if len(raw) < 1+MACLen+2 {
		return nil, fmt.Errorf("signal: whisper message too short (%d)", len(raw))
	}
	if raw[0] != VersionByte {
		return nil, fmt.Errorf("%w: 0x%02x", ErrInvalidVersion, raw[0])
	}
	body := raw[1 : len(raw)-MACLen]
	msg := &WhisperMessage{
		RawWithoutMAC: raw[:len(raw)-MACLen],
	}
	copy(msg.MAC[:], raw[len(raw)-MACLen:])

	for len(body) > 0 {
		num, typ, n, err := wire.ConsumeTag(body)
		if err != nil {
			return nil, err
		}
		body = body[n:]
		switch {
		case num == 1 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			rk, err := decodeDJBPub(b)
			if err != nil {
				return nil, err
			}
			msg.RatchetKey = rk
			body = body[n:]
		case num == 2 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.Counter = uint32(v)
			body = body[n:]
		case num == 3 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.PreviousCounter = uint32(v)
			body = body[n:]
		case num == 4 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			msg.Ciphertext = append([]byte(nil), b...)
			body = body[n:]
		default:
			n, err := wire.SkipField(body, typ)
			if err != nil {
				return nil, err
			}
			body = body[n:]
		}
	}
	return msg, nil
}

// PreKeyWhisperMessage is a Signal v3 X3DH session-initiation message ("pkmsg").
type PreKeyWhisperMessage struct {
	RegistrationID uint32   // field 5
	PreKeyID       uint32   // field 1 (optional)
	HasPreKeyID    bool
	SignedPreKeyID uint32   // field 6
	BaseKey        [32]byte // field 2 (33 bytes with 0x05)
	IdentityKey    [32]byte // field 3 (33 bytes with 0x05)
	Message        []byte   // field 4 (full serialized WhisperMessage)
}

func (m *PreKeyWhisperMessage) Marshal() []byte {
	var proto []byte
	proto = wire.AppendUint32(proto, 5, m.RegistrationID)
	if m.HasPreKeyID {
		proto = wire.AppendUint32(proto, 1, m.PreKeyID)
	}
	proto = wire.AppendUint32(proto, 6, m.SignedPreKeyID)
	proto = wire.AppendBytes(proto, 2, encodeDJBPub(m.BaseKey))
	proto = wire.AppendBytes(proto, 3, encodeDJBPub(m.IdentityKey))
	proto = wire.AppendBytes(proto, 4, m.Message)

	out := make([]byte, 1+len(proto))
	out[0] = VersionByte
	copy(out[1:], proto)
	return out
}

func UnmarshalPreKeyWhisperMessage(raw []byte) (*PreKeyWhisperMessage, error) {
	if len(raw) < 2 {
		return nil, fmt.Errorf("signal: prekey message too short")
	}
	if raw[0] != VersionByte {
		return nil, fmt.Errorf("%w: 0x%02x", ErrInvalidVersion, raw[0])
	}
	body := raw[1:]
	msg := &PreKeyWhisperMessage{}
	for len(body) > 0 {
		num, typ, n, err := wire.ConsumeTag(body)
		if err != nil {
			return nil, err
		}
		body = body[n:]
		switch {
		case num == 1 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.PreKeyID = uint32(v)
			msg.HasPreKeyID = true
			body = body[n:]
		case num == 2 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			k, err := decodeDJBPub(b)
			if err != nil {
				return nil, err
			}
			msg.BaseKey = k
			body = body[n:]
		case num == 3 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			k, err := decodeDJBPub(b)
			if err != nil {
				return nil, err
			}
			msg.IdentityKey = k
			body = body[n:]
		case num == 4 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			msg.Message = append([]byte(nil), b...)
			body = body[n:]
		case num == 5 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.RegistrationID = uint32(v)
			body = body[n:]
		case num == 6 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.SignedPreKeyID = uint32(v)
			body = body[n:]
		default:
			n, err := wire.SkipField(body, typ)
			if err != nil {
				return nil, err
			}
			body = body[n:]
		}
	}
	return msg, nil
}

// SenderKeyDistributionMessage carries group sender key state to group members.
type SenderKeyDistributionMessage struct {
	ID         uint32   // field 1
	Iteration  uint32   // field 2
	ChainKey   [32]byte // field 3
	SigningKey [32]byte // field 4 (33 bytes with 0x05)
}

func (m *SenderKeyDistributionMessage) Marshal() []byte {
	var proto []byte
	proto = wire.AppendUint32(proto, 1, m.ID)
	proto = wire.AppendUint32(proto, 2, m.Iteration)
	proto = wire.AppendBytes(proto, 3, m.ChainKey[:])
	proto = wire.AppendBytes(proto, 4, encodeDJBPub(m.SigningKey))
	out := make([]byte, 1+len(proto))
	out[0] = VersionByte
	copy(out[1:], proto)
	return out
}

func UnmarshalSenderKeyDistributionMessage(raw []byte) (*SenderKeyDistributionMessage, error) {
	if len(raw) < 2 || raw[0] != VersionByte {
		return nil, ErrInvalidVersion
	}
	body := raw[1:]
	msg := &SenderKeyDistributionMessage{}
	for len(body) > 0 {
		num, typ, n, err := wire.ConsumeTag(body)
		if err != nil {
			return nil, err
		}
		body = body[n:]
		switch {
		case num == 1 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.ID = uint32(v)
			body = body[n:]
		case num == 2 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.Iteration = uint32(v)
			body = body[n:]
		case num == 3 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			if len(b) != 32 {
				return nil, fmt.Errorf("signal: invalid sender chain key len %d", len(b))
			}
			copy(msg.ChainKey[:], b)
			body = body[n:]
		case num == 4 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			k, err := decodeDJBPub(b)
			if err != nil {
				return nil, err
			}
			msg.SigningKey = k
			body = body[n:]
		default:
			n, err := wire.SkipField(body, typ)
			if err != nil {
				return nil, err
			}
			body = body[n:]
		}
	}
	return msg, nil
}

// SenderKeyMessage is a Signal v3 group message ("skmsg"): 0x33 || proto || 64-byte XEdDSA sig.
type SenderKeyMessage struct {
	ID            uint32 // field 1
	Iteration     uint32 // field 2
	Ciphertext    []byte // field 3
	Signature     [64]byte
	RawWithoutSig []byte
}

func (m *SenderKeyMessage) MarshalWithoutSig() []byte {
	var proto []byte
	proto = wire.AppendUint32(proto, 1, m.ID)
	proto = wire.AppendUint32(proto, 2, m.Iteration)
	proto = wire.AppendBytes(proto, 3, m.Ciphertext)
	out := make([]byte, 1+len(proto))
	out[0] = VersionByte
	copy(out[1:], proto)
	return out
}

func UnmarshalSenderKeyMessage(raw []byte) (*SenderKeyMessage, error) {
	if len(raw) < 1+64+2 {
		return nil, fmt.Errorf("signal: sender key message too short")
	}
	if raw[0] != VersionByte {
		return nil, ErrInvalidVersion
	}
	body := raw[1 : len(raw)-64]
	msg := &SenderKeyMessage{
		RawWithoutSig: raw[:len(raw)-64],
	}
	copy(msg.Signature[:], raw[len(raw)-64:])
	for len(body) > 0 {
		num, typ, n, err := wire.ConsumeTag(body)
		if err != nil {
			return nil, err
		}
		body = body[n:]
		switch {
		case num == 1 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.ID = uint32(v)
			body = body[n:]
		case num == 2 && typ == wire.WireVarint:
			v, n, err := wire.ConsumeVarint(body)
			if err != nil {
				return nil, err
			}
			msg.Iteration = uint32(v)
			body = body[n:]
		case num == 3 && typ == wire.WireBytes:
			b, n, err := wire.ConsumeBytes(body)
			if err != nil {
				return nil, err
			}
			msg.Ciphertext = append([]byte(nil), b...)
			body = body[n:]
		default:
			n, err := wire.SkipField(body, typ)
			if err != nil {
				return nil, err
			}
			body = body[n:]
		}
	}
	return msg, nil
}
