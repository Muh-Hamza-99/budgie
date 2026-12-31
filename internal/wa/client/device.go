package client

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"

	"budgie/internal/store"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
	"budgie/internal/wa/xeddsa"
)

// DefaultWAVersion is the WhatsApp Web protocol version advertised in ClientPayload.
var DefaultWAVersion = wire.AppVersion{
	Primary:   2,
	Secondary: 3000,
	Tertiary:  1060380832,
}

// Device holds the in-memory cryptographic identity for the local companion device.
type Device struct {
	JID              types.JID
	LID              types.JID
	RegistrationID   uint32
	NoiseKey         xeddsa.KeyPair
	IdentityKey      xeddsa.KeyPair
	SignedPreKeyID   uint32
	SignedPreKey     xeddsa.KeyPair
	SignedPreKeySig  [64]byte
	ADVSecret        []byte
	ADVDetails       []byte
	ADVAccountSig    []byte
	ADVAccountSigKey []byte
	ADVDeviceSig     []byte
	PushName         string
	Platform         string
	RoutingInfo      []byte
}

func (d *Device) IsPaired() bool {
	return !d.JID.IsEmpty()
}

// NewFreshDevice generates a new unpaired companion identity with Curve25519 Noise/Identity/SignedPreKey keys.
func NewFreshDevice() (*Device, error) {
	noiseKP, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	identKP, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	spkKP, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	// Signal signed prekey signature is over 33-byte DJB pubkey (0x05 || pub).
	spkPub33 := make([]byte, 33)
	spkPub33[0] = 0x05
	copy(spkPub33[1:], spkKP.Pub[:])
	spkSig, err := xeddsa.Sign(identKP.Priv, spkPub33)
	if err != nil {
		return nil, err
	}

	var regBytes [4]byte
	if _, err := rand.Read(regBytes[:]); err != nil {
		return nil, err
	}
	regID := binary.BigEndian.Uint32(regBytes[:]) & 0x3FFF
	if regID == 0 {
		regID = 1
	}

	advSecret := make([]byte, 32)
	if _, err := rand.Read(advSecret); err != nil {
		return nil, err
	}

	return &Device{
		RegistrationID:  regID,
		NoiseKey:        noiseKP,
		IdentityKey:     identKP,
		SignedPreKeyID:  1,
		SignedPreKey:    spkKP,
		SignedPreKeySig: spkSig,
		ADVSecret:       advSecret,
	}, nil
}

// LoadOrCreateDevice loads the paired device from SQLite or generates a fresh unpaired one.
func LoadOrCreateDevice(ctx context.Context, st *store.Store) (*Device, error) {
	rec, err := st.LoadDevice(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return NewFreshDevice()
	}
	if err != nil {
		return nil, err
	}
	return deviceFromRecord(rec)
}

func deviceFromRecord(rec store.DeviceRecord) (*Device, error) {
	jid, _ := types.ParseJID(rec.JID)
	lid, _ := types.ParseJID(rec.LID)
	nPriv, err := xeddsa.ParseKey32(rec.NoisePriv)
	if err != nil {
		return nil, fmt.Errorf("invalid stored noise key: %w", err)
	}
	nKP, err := xeddsa.KeyPairFromPrivate(nPriv)
	if err != nil {
		return nil, err
	}
	iPriv, err := xeddsa.ParseKey32(rec.IdentityPriv)
	if err != nil {
		return nil, fmt.Errorf("invalid stored identity key: %w", err)
	}
	iKP, err := xeddsa.KeyPairFromPrivate(iPriv)
	if err != nil {
		return nil, err
	}
	sPriv, err := xeddsa.ParseKey32(rec.SignedPreKeyPriv)
	if err != nil {
		return nil, fmt.Errorf("invalid stored signed prekey: %w", err)
	}
	sKP, err := xeddsa.KeyPairFromPrivate(sPriv)
	if err != nil {
		return nil, err
	}
	var spkSig [64]byte
	copy(spkSig[:], rec.SignedPreKeySig)

	return &Device{
		JID:              jid,
		LID:              lid,
		RegistrationID:   rec.RegistrationID,
		NoiseKey:         nKP,
		IdentityKey:      iKP,
		SignedPreKeyID:   rec.SignedPreKeyID,
		SignedPreKey:     sKP,
		SignedPreKeySig:  spkSig,
		ADVSecret:        rec.ADVSecret,
		ADVDetails:       rec.ADVDetails,
		ADVAccountSig:    rec.ADVAccountSig,
		ADVAccountSigKey: rec.ADVAccountSigKey,
		ADVDeviceSig:     rec.ADVDeviceSig,
		PushName:         rec.PushName,
		Platform:         rec.Platform,
		RoutingInfo:      rec.RoutingInfo,
	}, nil
}

func (d *Device) ToRecord() store.DeviceRecord {
	return store.DeviceRecord{
		JID:              d.JID.String(),
		LID:              d.LID.String(),
		RegistrationID:   d.RegistrationID,
		NoisePriv:        d.NoiseKey.Priv[:],
		NoisePub:         d.NoiseKey.Pub[:],
		IdentityPriv:     d.IdentityKey.Priv[:],
		IdentityPub:      d.IdentityKey.Pub[:],
		SignedPreKeyID:   d.SignedPreKeyID,
		SignedPreKeyPriv: d.SignedPreKey.Priv[:],
		SignedPreKeyPub:  d.SignedPreKey.Pub[:],
		SignedPreKeySig:  d.SignedPreKeySig[:],
		ADVSecret:        d.ADVSecret,
		ADVDetails:       d.ADVDetails,
		ADVAccountSig:    d.ADVAccountSig,
		ADVAccountSigKey: d.ADVAccountSigKey,
		ADVDeviceSig:     d.ADVDeviceSig,
		PushName:         d.PushName,
		Platform:         d.Platform,
		RoutingInfo:      d.RoutingInfo,
	}
}

// BuildClientPayload constructs the Noise ClientFinish payload for pairing or login.
func (d *Device) BuildClientPayload(ver wire.AppVersion) *wire.ClientPayload {
	if ver.Primary == 0 {
		ver = DefaultWAVersion
	}
	payload := &wire.ClientPayload{
		UserAgent: &wire.UserAgent{
			Platform:       14, // WEB
			AppVersion:     ver,
			MCC:            "000",
			MNC:            "000",
			OSVersion:      "0.1",
			Manufacturer:   "",
			Device:         "Desktop",
			OSBuildNumber:  "0.1",
			ReleaseChannel: 0, // RELEASE
			LocaleLang:     "en",
			LocaleCountry:  "US",
		},
		WebInfo: &wire.WebInfo{
			WebSubPlatform: 0, // WEB_BROWSER
		},
		ConnectType:   1, // WIFI_UNKNOWN
		ConnectReason: 1, // USER_ACTIVATED
	}

	if d.IsPaired() {
		payload.Username = d.JID.UserInt()
		payload.HasUsername = true
		payload.Device = uint32(d.JID.Device)
		payload.HasDevice = true
		payload.Passive = true
		payload.HasPassive = true
		payload.Pull = true
		payload.HasPull = true
		payload.LIDDBMigrated = true
		payload.LC = 1
		return payload
	}

	var regID [4]byte
	binary.BigEndian.PutUint32(regID[:], d.RegistrationID)
	var skeyID [4]byte
	binary.BigEndian.PutUint32(skeyID[:], d.SignedPreKeyID)
	verStr := fmt.Sprintf("%d.%d.%d", ver.Primary, ver.Secondary, ver.Tertiary)
	buildHash := md5.Sum([]byte(verStr))
	props := (&wire.DeviceProps{
		OS:              "Budgie",
		Version:         wire.AppVersion{Primary: 0, Secondary: 1, Tertiary: 0},
		PlatformType:    0,
		RequireFullSync: false,
		StorageQuotaMB:  10240,
		InlineBootstrap: true,
	}).Marshal()

	payload.Passive = false
	payload.HasPassive = true
	payload.Pull = false
	payload.HasPull = true
	payload.DevicePairingData = &wire.DevicePairingRegistrationData{
		ERegID:      regID[:],
		EKeyType:    []byte{0x05},
		EIdent:      d.IdentityKey.Pub[:],
		ESkeyID:     skeyID[1:], // 3 bytes big-endian
		ESkeyVal:    d.SignedPreKey.Pub[:],
		ESkeySig:    d.SignedPreKeySig[:],
		BuildHash:   buildHash[:],
		DeviceProps: props,
	}
	return payload
}
