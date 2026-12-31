package signal

import (
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"budgie/internal/wa/xeddsa"
)

const (
	maxSkippedKeysPerChain = 2000
	maxReceiverChains      = 5
)

// PreKeyBundle holds a remote device's published X3DH bundle fetched via WhatsApp "encrypt" IQ.
type PreKeyBundle struct {
	RegistrationID uint32
	IdentityKey    [32]byte
	SignedPreKeyID uint32
	SignedPreKey   [32]byte
	SignedPreKeySig [64]byte
	PreKeyID       uint32
	PreKey         [32]byte
	HasPreKey      bool
}

// LocalIdentity holds the local device's Signal identity and signed prekey.
type LocalIdentity struct {
	RegistrationID uint32
	IdentityKey    xeddsa.KeyPair
	SignedPreKeyID uint32
	SignedPreKey   xeddsa.KeyPair
}

type messageKeyMaterial struct {
	CipherKey [32]byte `json:"ck"`
	MACKey    [32]byte `json:"mk"`
	IV        [16]byte `json:"iv"`
}

type receiverChain struct {
	RatchetPub  [32]byte                      `json:"rpub"`
	ChainKey    [32]byte                      `json:"ck"`
	Counter     uint32                        `json:"n"`
	SkippedKeys map[uint32]messageKeyMaterial `json:"sk,omitempty"`
}

type pendingPreKey struct {
	PreKeyID       uint32   `json:"pkid"`
	HasPreKeyID    bool     `json:"hpk"`
	SignedPreKeyID uint32   `json:"spkid"`
	BaseKey        [32]byte `json:"bk"`
}

// SessionState stores a single 1:1 Signal Double Ratchet state.
type SessionState struct {
	LocalIdentityPub  [32]byte        `json:"lid"`
	RemoteIdentityPub [32]byte        `json:"rid"`
	LocalRegID        uint32          `json:"lreg"`
	RemoteRegID       uint32          `json:"rreg"`
	RootKey           [32]byte        `json:"rk"`
	SendRatchetPriv   [32]byte        `json:"srpriv"`
	SendRatchetPub    [32]byte        `json:"srpub"`
	SendChainKey      [32]byte        `json:"sck"`
	SendCounter       uint32          `json:"sn"`
	PreviousCounter   uint32          `json:"pn"`
	ReceiverChains    []receiverChain `json:"rc,omitempty"`
	PendingPreKey     *pendingPreKey  `json:"ppk,omitempty"`
	BaseKey           [32]byte        `json:"bk"`
}

// SessionRecord stores the active session plus recent archived sessions for late packets.
type SessionRecord struct {
	Current  *SessionState  `json:"cur"`
	Previous []SessionState `json:"prev,omitempty"`
}

func (r *SessionRecord) Marshal() ([]byte, error) {
	return json.Marshal(r)
}

func UnmarshalSessionRecord(raw []byte) (*SessionRecord, error) {
	if len(raw) == 0 {
		return nil, ErrNoSession
	}
	var rec SessionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if rec.Current == nil {
		return nil, ErrNoSession
	}
	return &rec, nil
}

// InitSessionFromBundle initializes an outbound X3DH + Double Ratchet session with a remote PreKeyBundle.
func InitSessionFromBundle(local LocalIdentity, bundle PreKeyBundle) (*SessionRecord, error) {
	// Verify signed prekey signature (signed over 33-byte DJB pubkey 0x05||SPK).
	if !xeddsa.Verify(bundle.IdentityKey, encodeDJBPub(bundle.SignedPreKey), bundle.SignedPreKeySig) {
		return nil, fmt.Errorf("%w: invalid remote signed prekey signature", ErrInvalidSignature)
	}

	ourBase, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	ourSendingRatchet, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, err
	}

	// X3DH master secret: 0xFF*32 || DH(IK_A, SPK_B) || DH(EK_A, IK_B) || DH(EK_A, SPK_B) [|| DH(EK_A, OPK_B)]
	var secret []byte
	for i := 0; i < 32; i++ {
		secret = append(secret, 0xFF)
	}
	dh1, err := xeddsa.X25519(local.IdentityKey.Priv, bundle.SignedPreKey)
	if err != nil {
		return nil, err
	}
	dh2, err := xeddsa.X25519(ourBase.Priv, bundle.IdentityKey)
	if err != nil {
		return nil, err
	}
	dh3, err := xeddsa.X25519(ourBase.Priv, bundle.SignedPreKey)
	if err != nil {
		return nil, err
	}
	secret = append(secret, dh1[:]...)
	secret = append(secret, dh2[:]...)
	secret = append(secret, dh3[:]...)
	if bundle.HasPreKey {
		dh4, err := xeddsa.X25519(ourBase.Priv, bundle.PreKey)
		if err != nil {
			return nil, err
		}
		secret = append(secret, dh4[:]...)
	}

	derived, err := deriveHKDF(secret, nil, "WhisperText", 64)
	if err != nil {
		return nil, err
	}
	var rootKey [32]byte
	copy(rootKey[:], derived[:32])

	// Perform initial sending DH ratchet step against receiver's signed prekey.
	dhSend, err := xeddsa.X25519(ourSendingRatchet.Priv, bundle.SignedPreKey)
	if err != nil {
		return nil, err
	}
	rootKey, sendChain, err := deriveRootAndChain(rootKey, dhSend)
	if err != nil {
		return nil, err
	}

	st := &SessionState{
		LocalIdentityPub:  local.IdentityKey.Pub,
		RemoteIdentityPub: bundle.IdentityKey,
		LocalRegID:        local.RegistrationID,
		RemoteRegID:       bundle.RegistrationID,
		RootKey:           rootKey,
		SendRatchetPriv:   ourSendingRatchet.Priv,
		SendRatchetPub:    ourSendingRatchet.Pub,
		SendChainKey:      sendChain,
		BaseKey:           ourBase.Pub,
		PendingPreKey: &pendingPreKey{
			PreKeyID:       bundle.PreKeyID,
			HasPreKeyID:    bundle.HasPreKey,
			SignedPreKeyID: bundle.SignedPreKeyID,
			BaseKey:        ourBase.Pub,
		},
	}
	return &SessionRecord{Current: st}, nil
}

// Encrypt encrypts plaintext into either a "pkmsg" (if session still has PendingPreKey) or "msg".
func (r *SessionRecord) Encrypt(plaintext []byte) (encType string, wireBytes []byte, err error) {
	if r == nil || r.Current == nil {
		return "", nil, ErrNoSession
	}
	st := r.Current
	nextChain, cipherKey, macKey, iv, err := stepChainKey(st.SendChainKey)
	if err != nil {
		return "", nil, err
	}
	ct, err := aesCBCEncrypt(cipherKey, iv, plaintext)
	if err != nil {
		return "", nil, err
	}

	wm := &WhisperMessage{
		RatchetKey:      st.SendRatchetPub,
		Counter:         st.SendCounter,
		PreviousCounter: st.PreviousCounter,
		Ciphertext:      ct,
	}
	withoutMAC := wm.MarshalWithoutMAC()
	mac := computeWhisperMAC(macKey, st.LocalIdentityPub, st.RemoteIdentityPub, withoutMAC)
	whisperRaw := append(withoutMAC, mac[:]...)

	st.SendChainKey = nextChain
	st.SendCounter++

	if st.PendingPreKey != nil {
		pkm := &PreKeyWhisperMessage{
			RegistrationID: st.LocalRegID,
			PreKeyID:       st.PendingPreKey.PreKeyID,
			HasPreKeyID:    st.PendingPreKey.HasPreKeyID,
			SignedPreKeyID: st.PendingPreKey.SignedPreKeyID,
			BaseKey:        st.PendingPreKey.BaseKey,
			IdentityKey:    st.LocalIdentityPub,
			Message:        whisperRaw,
		}
		return "pkmsg", pkm.Marshal(), nil
	}
	return "msg", whisperRaw, nil
}

// DecryptPreKeyMessage establishes (or reuses) a session from an incoming "pkmsg" and decrypts it.
// lookupPreKey resolves an optional local one-time prekey private key by ID.
func DecryptPreKeyMessage(
	rec *SessionRecord,
	local LocalIdentity,
	raw []byte,
	lookupPreKey func(id uint32) ([32]byte, bool, error),
) (*SessionRecord, []byte, uint32, bool, error) {
	pkm, err := UnmarshalPreKeyWhisperMessage(raw)
	if err != nil {
		return rec, nil, 0, false, err
	}

	// If we already have a session with this exact BaseKey, reuse it without re-running X3DH.
	if rec != nil && rec.hasBaseKey(pkm.BaseKey) {
		pt, err := rec.DecryptWhisperMessage(pkm.Message)
		return rec, pt, 0, false, err
	}

	var oneTimePriv [32]byte
	var usedPreKey bool
	if pkm.HasPreKeyID && lookupPreKey != nil {
		k, ok, err := lookupPreKey(pkm.PreKeyID)
		if err != nil {
			return rec, nil, 0, false, err
		}
		if ok {
			oneTimePriv = k
			usedPreKey = true
		}
	}

	// Responder X3DH: 0xFF*32 || DH(SPK_B, IK_A) || DH(IK_B, EK_A) || DH(SPK_B, EK_A) [|| DH(OPK_B, EK_A)]
	var secret []byte
	for i := 0; i < 32; i++ {
		secret = append(secret, 0xFF)
	}
	dh1, err := xeddsa.X25519(local.SignedPreKey.Priv, pkm.IdentityKey)
	if err != nil {
		return rec, nil, 0, false, err
	}
	dh2, err := xeddsa.X25519(local.IdentityKey.Priv, pkm.BaseKey)
	if err != nil {
		return rec, nil, 0, false, err
	}
	dh3, err := xeddsa.X25519(local.SignedPreKey.Priv, pkm.BaseKey)
	if err != nil {
		return rec, nil, 0, false, err
	}
	secret = append(secret, dh1[:]...)
	secret = append(secret, dh2[:]...)
	secret = append(secret, dh3[:]...)
	if usedPreKey {
		dh4, err := xeddsa.X25519(oneTimePriv, pkm.BaseKey)
		if err != nil {
			return rec, nil, 0, false, err
		}
		secret = append(secret, dh4[:]...)
	}

	derived, err := deriveHKDF(secret, nil, "WhisperText", 64)
	if err != nil {
		return rec, nil, 0, false, err
	}
	var rootKey, sendChain [32]byte
	copy(rootKey[:], derived[:32])
	copy(sendChain[:], derived[32:64])

	newState := &SessionState{
		LocalIdentityPub:  local.IdentityKey.Pub,
		RemoteIdentityPub: pkm.IdentityKey,
		LocalRegID:        local.RegistrationID,
		RemoteRegID:       pkm.RegistrationID,
		RootKey:           rootKey,
		SendRatchetPriv:   local.SignedPreKey.Priv,
		SendRatchetPub:    local.SignedPreKey.Pub,
		SendChainKey:      sendChain,
		BaseKey:           pkm.BaseKey,
	}

	nextRec := &SessionRecord{Current: newState}
	if rec != nil && rec.Current != nil {
		nextRec.Previous = append([]SessionState{*rec.Current}, rec.Previous...)
		if len(nextRec.Previous) > 20 {
			nextRec.Previous = nextRec.Previous[:20]
		}
	}

	pt, err := nextRec.DecryptWhisperMessage(pkm.Message)
	if err != nil {
		return rec, nil, 0, false, err
	}
	return nextRec, pt, pkm.PreKeyID, usedPreKey, nil
}

func (r *SessionRecord) hasBaseKey(bk [32]byte) bool {
	if r.Current != nil && r.Current.BaseKey == bk {
		return true
	}
	for i := range r.Previous {
		if r.Previous[i].BaseKey == bk {
			return true
		}
	}
	return false
}

// DecryptWhisperMessage decrypts an incoming "msg" against the active or archived sessions.
func (r *SessionRecord) DecryptWhisperMessage(raw []byte) ([]byte, error) {
	if r == nil || r.Current == nil {
		return nil, ErrNoSession
	}
	wm, err := UnmarshalWhisperMessage(raw)
	if err != nil {
		return nil, err
	}

	if pt, err := decryptWithState(r.Current, wm); err == nil {
		// Once we hear back from peer, clear PendingPreKey so future sends use "msg".
		r.Current.PendingPreKey = nil
		return pt, nil
	} else {
		firstErr := err
		for i := range r.Previous {
			if pt, perr := decryptWithState(&r.Previous[i], wm); perr == nil {
				return pt, nil
			}
		}
		return nil, firstErr
	}
}

func decryptWithState(st *SessionState, wm *WhisperMessage) ([]byte, error) {
	chainIdx := -1
	for i := range st.ReceiverChains {
		if st.ReceiverChains[i].RatchetPub == wm.RatchetKey {
			chainIdx = i
			break
		}
	}

	// Copy state so failed MAC/decryption does not mutate the live session.
	var workingChain receiverChain
	var newRoot, newSendChain [32]byte
	var newSendKP xeddsa.KeyPair
	didRatchet := false

	if chainIdx >= 0 {
		workingChain = cloneReceiverChain(st.ReceiverChains[chainIdx])
	} else {
		// New remote ratchet public key: perform a DH ratchet step.
		dhRecv, err := xeddsa.X25519(st.SendRatchetPriv, wm.RatchetKey)
		if err != nil {
			return nil, err
		}
		rk1, recvChainKey, err := deriveRootAndChain(st.RootKey, dhRecv)
		if err != nil {
			return nil, err
		}
		newSendKP, err = xeddsa.GenerateKeyPair()
		if err != nil {
			return nil, err
		}
		dhSend, err := xeddsa.X25519(newSendKP.Priv, wm.RatchetKey)
		if err != nil {
			return nil, err
		}
		newRoot, newSendChain, err = deriveRootAndChain(rk1, dhSend)
		if err != nil {
			return nil, err
		}
		workingChain = receiverChain{
			RatchetPub:  wm.RatchetKey,
			ChainKey:    recvChainKey,
			Counter:     0,
			SkippedKeys: make(map[uint32]messageKeyMaterial),
		}
		didRatchet = true
	}

	// Locate or derive the message key for wm.Counter.
	var mk messageKeyMaterial
	if wm.Counter < workingChain.Counter {
		var ok bool
		mk, ok = workingChain.SkippedKeys[wm.Counter]
		if !ok {
			return nil, fmt.Errorf("%w: got %d < %d (rpub=%s)", ErrKeyTooOld, wm.Counter, workingChain.Counter, hex.EncodeToString(wm.RatchetKey[:4]))
		}
		delete(workingChain.SkippedKeys, wm.Counter)
	} else {
		if wm.Counter-workingChain.Counter > maxSkippedKeysPerChain {
			return nil, fmt.Errorf("signal: skipped too many messages (%d)", wm.Counter-workingChain.Counter)
		}
		for workingChain.Counter < wm.Counter {
			nextCK, ck, mak, iv, err := stepChainKey(workingChain.ChainKey)
			if err != nil {
				return nil, err
			}
			if workingChain.SkippedKeys == nil {
				workingChain.SkippedKeys = make(map[uint32]messageKeyMaterial)
			}
			workingChain.SkippedKeys[workingChain.Counter] = messageKeyMaterial{CipherKey: ck, MACKey: mak, IV: iv}
			workingChain.ChainKey = nextCK
			workingChain.Counter++
		}
		nextCK, ck, mak, iv, err := stepChainKey(workingChain.ChainKey)
		if err != nil {
			return nil, err
		}
		mk = messageKeyMaterial{CipherKey: ck, MACKey: mak, IV: iv}
		workingChain.ChainKey = nextCK
		workingChain.Counter++
	}

	// Verify MAC before decrypting.
	expectedMAC := computeWhisperMAC(mk.MACKey, st.RemoteIdentityPub, st.LocalIdentityPub, wm.RawWithoutMAC)
	if !hmac.Equal(expectedMAC[:], wm.MAC[:]) {
		return nil, ErrInvalidMAC
	}

	pt, err := aesCBCDecrypt(mk.CipherKey, mk.IV, wm.Ciphertext)
	if err != nil {
		return nil, err
	}

	// Commit mutated ratchet state only after authentication + decryption succeed.
	if didRatchet {
		st.PreviousCounter = st.SendCounter
		st.SendCounter = 0
		st.RootKey = newRoot
		st.SendRatchetPriv = newSendKP.Priv
		st.SendRatchetPub = newSendKP.Pub
		st.SendChainKey = newSendChain
		st.ReceiverChains = append([]receiverChain{workingChain}, st.ReceiverChains...)
		if len(st.ReceiverChains) > maxReceiverChains {
			st.ReceiverChains = st.ReceiverChains[:maxReceiverChains]
		}
	} else {
		st.ReceiverChains[chainIdx] = workingChain
	}
	return pt, nil
}

func cloneReceiverChain(c receiverChain) receiverChain {
	out := c
	if len(c.SkippedKeys) > 0 {
		out.SkippedKeys = make(map[uint32]messageKeyMaterial, len(c.SkippedKeys))
		for k, v := range c.SkippedKeys {
			out.SkippedKeys[k] = v
		}
	}
	return out
}
