package wire

// --- Companion ADV messages (WAAdv) ---

type ADVDeviceIdentity struct {
	RawID       uint32 // field 1
	Timestamp   uint64 // field 2
	KeyIndex    uint32 // field 3
	AccountType uint32 // field 4 (0 = E2EE, 1 = HOSTED)
	DeviceType  uint32 // field 5
}

type ADVSignedDeviceIdentity struct {
	Details             []byte // field 1
	AccountSignatureKey []byte // field 2
	AccountSignature    []byte // field 3
	DeviceSignature     []byte // field 4
}

type ADVSignedDeviceIdentityHMAC struct {
	Details     []byte // field 1
	HMAC        []byte // field 2
	AccountType uint32 // field 3
}

func (m *ADVDeviceIdentity) Marshal() []byte {
	var b []byte
	b = AppendUint32(b, 1, m.RawID)
	b = AppendUint64(b, 2, m.Timestamp)
	b = AppendUint32(b, 3, m.KeyIndex)
	if m.AccountType != 0 {
		b = AppendUint32(b, 4, m.AccountType)
	}
	if m.DeviceType != 0 {
		b = AppendUint32(b, 5, m.DeviceType)
	}
	return b
}

func UnmarshalADVDeviceIdentity(b []byte) (ADVDeviceIdentity, error) {
	var out ADVDeviceIdentity
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.RawID = uint32(v)
			b = b[n:]
		case num == 2 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Timestamp = v
			b = b[n:]
		case num == 3 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.KeyIndex = uint32(v)
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.AccountType = uint32(v)
			b = b[n:]
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.DeviceType = uint32(v)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func (m *ADVSignedDeviceIdentity) Marshal() []byte {
	var b []byte
	if len(m.Details) > 0 {
		b = AppendBytes(b, 1, m.Details)
	}
	if len(m.AccountSignatureKey) > 0 {
		b = AppendBytes(b, 2, m.AccountSignatureKey)
	}
	if len(m.AccountSignature) > 0 {
		b = AppendBytes(b, 3, m.AccountSignature)
	}
	if len(m.DeviceSignature) > 0 {
		b = AppendBytes(b, 4, m.DeviceSignature)
	}
	return b
}

func UnmarshalADVSignedDeviceIdentity(b []byte) (ADVSignedDeviceIdentity, error) {
	var out ADVSignedDeviceIdentity
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Details = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.AccountSignatureKey = cloneBytes(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.AccountSignature = cloneBytes(raw)
			b = b[n:]
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.DeviceSignature = cloneBytes(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func (m *ADVSignedDeviceIdentityHMAC) Marshal() []byte {
	var b []byte
	if len(m.Details) > 0 {
		b = AppendBytes(b, 1, m.Details)
	}
	if len(m.HMAC) > 0 {
		b = AppendBytes(b, 2, m.HMAC)
	}
	if m.AccountType != 0 {
		b = AppendUint32(b, 3, m.AccountType)
	}
	return b
}

func UnmarshalADVSignedDeviceIdentityHMAC(b []byte) (ADVSignedDeviceIdentityHMAC, error) {
	var out ADVSignedDeviceIdentityHMAC
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Details = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.HMAC = cloneBytes(raw)
			b = b[n:]
		case num == 3 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.AccountType = uint32(v)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}
