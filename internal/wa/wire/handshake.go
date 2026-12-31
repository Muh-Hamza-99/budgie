package wire

// --- HandshakeMessage (WAWebProtobufsWa6) ---

type HandshakeMessage struct {
	ClientHello  *ClientHello
	ServerHello  *ServerHello
	ClientFinish *ClientFinish
}

type ClientHello struct {
	Ephemeral []byte // field 1
}

type ServerHello struct {
	Ephemeral []byte // field 1
	Static    []byte // field 2
	Payload   []byte // field 3
}

type ClientFinish struct {
	Static  []byte // field 1
	Payload []byte // field 2
}

func (m *HandshakeMessage) Marshal() []byte {
	var b []byte
	if m.ClientHello != nil {
		var sub []byte
		if len(m.ClientHello.Ephemeral) > 0 {
			sub = AppendBytes(sub, 1, m.ClientHello.Ephemeral)
		}
		b = AppendBytes(b, 2, sub)
	}
	if m.ServerHello != nil {
		var sub []byte
		if len(m.ServerHello.Ephemeral) > 0 {
			sub = AppendBytes(sub, 1, m.ServerHello.Ephemeral)
		}
		if len(m.ServerHello.Static) > 0 {
			sub = AppendBytes(sub, 2, m.ServerHello.Static)
		}
		if len(m.ServerHello.Payload) > 0 {
			sub = AppendBytes(sub, 3, m.ServerHello.Payload)
		}
		b = AppendBytes(b, 3, sub)
	}
	if m.ClientFinish != nil {
		var sub []byte
		if len(m.ClientFinish.Static) > 0 {
			sub = AppendBytes(sub, 1, m.ClientFinish.Static)
		}
		if len(m.ClientFinish.Payload) > 0 {
			sub = AppendBytes(sub, 2, m.ClientFinish.Payload)
		}
		b = AppendBytes(b, 4, sub)
	}
	return b
}

func UnmarshalHandshakeMessage(b []byte) (HandshakeMessage, error) {
	var m HandshakeMessage
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return m, err
		}
		b = b[n:]
		switch num {
		case 2:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			ch, err := unmarshalClientHello(raw)
			if err != nil {
				return m, err
			}
			m.ClientHello = &ch
		case 3:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			sh, err := unmarshalServerHello(raw)
			if err != nil {
				return m, err
			}
			m.ServerHello = &sh
		case 4:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			cf, err := unmarshalClientFinish(raw)
			if err != nil {
				return m, err
			}
			m.ClientFinish = &cf
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return m, err
			}
			b = b[n:]
		}
	}
	return m, nil
}

func unmarshalClientHello(b []byte) (ClientHello, error) {
	var m ClientHello
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return m, err
		}
		b = b[n:]
		if num == 1 && typ == WireBytes {
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Ephemeral = cloneBytes(raw)
			b = b[n:]
		} else {
			n, err := SkipField(b, typ)
			if err != nil {
				return m, err
			}
			b = b[n:]
		}
	}
	return m, nil
}

func unmarshalServerHello(b []byte) (ServerHello, error) {
	var m ServerHello
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return m, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Ephemeral = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Static = cloneBytes(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Payload = cloneBytes(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return m, err
			}
			b = b[n:]
		}
	}
	return m, nil
}

func unmarshalClientFinish(b []byte) (ClientFinish, error) {
	var m ClientFinish
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return m, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Static = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Payload = cloneBytes(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return m, err
			}
			b = b[n:]
		}
	}
	return m, nil
}

// --- NoiseCertificate & CertChain (WAWebProtobufsCert) ---

type CertChain struct {
	Leaf         *NoiseCertificate // field 1
	Intermediate *NoiseCertificate // field 2
}

type NoiseCertificate struct {
	Details   []byte // field 1
	Signature []byte // field 2
}

type CertDetails struct {
	Serial       uint32 // field 1
	IssuerSerial uint32 // field 2
	Key          []byte // field 3
	NotBefore    uint64 // field 4
	NotAfter     uint64 // field 5
}

func (c *CertChain) Marshal() []byte {
	var b []byte
	if c.Leaf != nil {
		b = AppendBytes(b, 1, c.Leaf.Marshal())
	}
	if c.Intermediate != nil {
		b = AppendBytes(b, 2, c.Intermediate.Marshal())
	}
	return b
}

func (c *NoiseCertificate) Marshal() []byte {
	var b []byte
	if len(c.Details) > 0 {
		b = AppendBytes(b, 1, c.Details)
	}
	if len(c.Signature) > 0 {
		b = AppendBytes(b, 2, c.Signature)
	}
	return b
}

func (d *CertDetails) Marshal() []byte {
	var b []byte
	b = AppendUint32(b, 1, d.Serial)
	b = AppendUint32(b, 2, d.IssuerSerial)
	if len(d.Key) > 0 {
		b = AppendBytes(b, 3, d.Key)
	}
	if d.NotBefore > 0 {
		b = AppendUint64(b, 4, d.NotBefore)
	}
	if d.NotAfter > 0 {
		b = AppendUint64(b, 5, d.NotAfter)
	}
	return b
}

func UnmarshalCertChain(b []byte) (CertChain, error) {
	var out CertChain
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
			b = b[n:]
			nc, err := unmarshalNoiseCert(raw)
			if err != nil {
				return out, err
			}
			out.Leaf = &nc
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			nc, err := unmarshalNoiseCert(raw)
			if err != nil {
				return out, err
			}
			out.Intermediate = &nc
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

func unmarshalNoiseCert(b []byte) (NoiseCertificate, error) {
	var out NoiseCertificate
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
			out.Signature = cloneBytes(raw)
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

func UnmarshalCertDetails(b []byte) (CertDetails, error) {
	var out CertDetails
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
			out.Serial = uint32(v)
			b = b[n:]
		case num == 2 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.IssuerSerial = uint32(v)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Key = cloneBytes(raw)
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.NotBefore = v
			b = b[n:]
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.NotAfter = v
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

// --- ClientPayload & DeviceProps ---

type ClientPayload struct {
	Username          uint64                         // field 1
	HasUsername       bool
	Passive           bool                           // field 3
	HasPassive        bool
	UserAgent         *UserAgent                     // field 5
	WebInfo           *WebInfo                       // field 6
	ConnectType       uint32                         // field 12 (1 = WIFI_UNKNOWN)
	ConnectReason     uint32                         // field 13 (1 = USER_ACTIVATED)
	Device            uint32                         // field 18
	HasDevice         bool
	DevicePairingData *DevicePairingRegistrationData // field 19
	LC                int32                          // field 24
	Pull              bool                           // field 33
	HasPull           bool
	LIDDBMigrated     bool                           // field 41
}

type UserAgent struct {
	Platform       uint32     // field 1 (14 = WEB)
	AppVersion     AppVersion // field 2
	MCC            string     // field 3
	MNC            string     // field 4
	OSVersion      string     // field 5
	Manufacturer   string     // field 6
	Device         string     // field 7
	OSBuildNumber  string     // field 8
	ReleaseChannel uint32     // field 10 (0 = RELEASE)
	LocaleLang     string     // field 11
	LocaleCountry  string     // field 12
}

type AppVersion struct {
	Primary   uint32 // field 1
	Secondary uint32 // field 2
	Tertiary  uint32 // field 3
}

type WebInfo struct {
	WebSubPlatform uint32 // field 4 (0 = WEB_BROWSER)
}

type DevicePairingRegistrationData struct {
	ERegID      []byte // field 1 (4-byte big-endian)
	EKeyType    []byte // field 2 (0x05)
	EIdent      []byte // field 3 (32-byte identity pub)
	ESkeyID     []byte // field 4 (3-byte big-endian signed prekey id)
	ESkeyVal    []byte // field 5 (32-byte signed prekey pub)
	ESkeySig    []byte // field 6 (64-byte XEdDSA sig)
	BuildHash   []byte // field 7 (16-byte md5 of WA version)
	DeviceProps []byte // field 8 (marshaled DeviceProps)
}

type DeviceProps struct {
	OS              string     // field 1
	Version         AppVersion // field 2
	PlatformType    uint32     // field 3 (0 = UNKNOWN, 1 = CHROME, 14 = DESKTOP)
	RequireFullSync bool       // field 4
	StorageQuotaMB  uint32     // historySyncConfig.storageQuotaMb (5 -> 3)
	InlineBootstrap bool       // historySyncConfig.inlineInitialPayloadInE2EeMsg (5 -> 4)
}

func (a AppVersion) Marshal() []byte {
	var b []byte
	b = AppendUint32(b, 1, a.Primary)
	b = AppendUint32(b, 2, a.Secondary)
	b = AppendUint32(b, 3, a.Tertiary)
	return b
}

func (d *DeviceProps) Marshal() []byte {
	var b []byte
	if d.OS != "" {
		b = AppendString(b, 1, d.OS)
	}
	b = AppendBytes(b, 2, d.Version.Marshal())
	b = AppendUint32(b, 3, d.PlatformType)
	b = AppendBool(b, 4, d.RequireFullSync)
	var hsc []byte
	if d.StorageQuotaMB > 0 {
		hsc = AppendUint32(hsc, 3, d.StorageQuotaMB)
	}
	if d.InlineBootstrap {
		hsc = AppendBool(hsc, 4, true)
	}
	if len(hsc) > 0 {
		b = AppendBytes(b, 5, hsc)
	}
	return b
}

func (p *ClientPayload) Marshal() []byte {
	var b []byte
	if p.HasUsername {
		b = AppendUint64(b, 1, p.Username)
	}
	if p.HasPassive {
		b = AppendBool(b, 3, p.Passive)
	}
	if p.UserAgent != nil {
		ua := p.UserAgent
		var u []byte
		u = AppendUint32(u, 1, ua.Platform)
		u = AppendBytes(u, 2, ua.AppVersion.Marshal())
		u = AppendString(u, 3, ua.MCC)
		u = AppendString(u, 4, ua.MNC)
		u = AppendString(u, 5, ua.OSVersion)
		u = AppendString(u, 6, ua.Manufacturer)
		u = AppendString(u, 7, ua.Device)
		u = AppendString(u, 8, ua.OSBuildNumber)
		u = AppendUint32(u, 10, ua.ReleaseChannel)
		u = AppendString(u, 11, ua.LocaleLang)
		u = AppendString(u, 12, ua.LocaleCountry)
		b = AppendBytes(b, 5, u)
	}
	if p.WebInfo != nil {
		var w []byte
		w = AppendUint32(w, 4, p.WebInfo.WebSubPlatform)
		b = AppendBytes(b, 6, w)
	}
	b = AppendUint32(b, 12, p.ConnectType)
	b = AppendUint32(b, 13, p.ConnectReason)
	if p.HasDevice {
		b = AppendUint32(b, 18, p.Device)
	}
	if p.DevicePairingData != nil {
		d := p.DevicePairingData
		var dp []byte
		dp = AppendBytes(dp, 1, d.ERegID)
		dp = AppendBytes(dp, 2, d.EKeyType)
		dp = AppendBytes(dp, 3, d.EIdent)
		dp = AppendBytes(dp, 4, d.ESkeyID)
		dp = AppendBytes(dp, 5, d.ESkeyVal)
		dp = AppendBytes(dp, 6, d.ESkeySig)
		dp = AppendBytes(dp, 7, d.BuildHash)
		dp = AppendBytes(dp, 8, d.DeviceProps)
		b = AppendBytes(b, 19, dp)
	}
	if p.LC != 0 {
		b = AppendUint32(b, 24, uint32(p.LC))
	}
	if p.HasPull {
		b = AppendBool(b, 33, p.Pull)
	}
	if p.LIDDBMigrated {
		b = AppendBool(b, 41, true)
	}
	return b
}
