package signal

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"budgie/internal/wa/xeddsa"
)

type senderMsgKey struct {
	CipherKey [32]byte `json:"ck"`
	IV        [16]byte `json:"iv"`
}

// SenderKeyState stores the symmetric chain and signing key for a single group sender.
type SenderKeyState struct {
	ID          uint32                  `json:"id"`
	Iteration   uint32                  `json:"iter"`
	ChainKey    [32]byte                `json:"ck"`
	SigningPriv [32]byte                `json:"spriv,omitempty"`
	SigningPub  [32]byte                `json:"spub"`
	HasPriv     bool                    `json:"hp,omitempty"`
	SkippedKeys map[uint32]senderMsgKey `json:"sk,omitempty"`
}

// SenderKeyRecord tracks active and recent sender keys for a (group, sender) pair.
type SenderKeyRecord struct {
	States []SenderKeyState `json:"states"`
}

func (r *SenderKeyRecord) Marshal() ([]byte, error) {
	return json.Marshal(r)
}

func UnmarshalSenderKeyRecord(raw []byte) (*SenderKeyRecord, error) {
	if len(raw) == 0 {
		return nil, ErrNoSenderKey
	}
	var rec SenderKeyRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if len(rec.States) == 0 {
		return nil, ErrNoSenderKey
	}
	return &rec, nil
}

// CreateSenderKey creates a fresh local SenderKeyRecord and its wire DistributionMessage.
func CreateSenderKey() (*SenderKeyRecord, *SenderKeyDistributionMessage, error) {
	var idBytes [4]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return nil, nil, err
	}
	keyID := binary.BigEndian.Uint32(idBytes[:]) & 0x7FFFFFFF

	var chainKey [32]byte
	if _, err := rand.Read(chainKey[:]); err != nil {
		return nil, nil, err
	}
	signKP, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, nil, err
	}

	st := SenderKeyState{
		ID:          keyID,
		Iteration:   0,
		ChainKey:    chainKey,
		SigningPriv: signKP.Priv,
		SigningPub:  signKP.Pub,
		HasPriv:     true,
		SkippedKeys: make(map[uint32]senderMsgKey),
	}
	rec := &SenderKeyRecord{States: []SenderKeyState{st}}
	dist := &SenderKeyDistributionMessage{
		ID:         keyID,
		Iteration:  0,
		ChainKey:   chainKey,
		SigningKey: signKP.Pub,
	}
	return rec, dist, nil
}

// CurrentDistribution builds a SenderKeyDistributionMessage from the current local state.
func (r *SenderKeyRecord) CurrentDistribution() (*SenderKeyDistributionMessage, error) {
	if r == nil || len(r.States) == 0 {
		return nil, ErrNoSenderKey
	}
	st := r.States[0]
	return &SenderKeyDistributionMessage{
		ID:         st.ID,
		Iteration:  st.Iteration,
		ChainKey:   st.ChainKey,
		SigningKey: st.SigningPub,
	}, nil
}

// ProcessSenderKeyDistribution records a remote group member's SenderKeyDistributionMessage.
func ProcessSenderKeyDistribution(rec *SenderKeyRecord, raw []byte) (*SenderKeyRecord, error) {
	dist, err := UnmarshalSenderKeyDistributionMessage(raw)
	if err != nil {
		return rec, err
	}
	st := SenderKeyState{
		ID:          dist.ID,
		Iteration:   dist.Iteration,
		ChainKey:    dist.ChainKey,
		SigningPub:  dist.SigningKey,
		SkippedKeys: make(map[uint32]senderMsgKey),
	}
	if rec == nil {
		return &SenderKeyRecord{States: []SenderKeyState{st}}, nil
	}
	// Replace if same key ID already exists, else prepend.
	filtered := make([]SenderKeyState, 0, len(rec.States)+1)
	filtered = append(filtered, st)
	for _, existing := range rec.States {
		if existing.ID != dist.ID {
			filtered = append(filtered, existing)
		}
	}
	if len(filtered) > 5 {
		filtered = filtered[:5]
	}
	rec.States = filtered
	return rec, nil
}

// GroupEncrypt encrypts plaintext into a Signal v3 "skmsg" signed with the sender's XEdDSA key.
func (r *SenderKeyRecord) GroupEncrypt(plaintext []byte) ([]byte, error) {
	if r == nil || len(r.States) == 0 || !r.States[0].HasPriv {
		return nil, ErrNoSenderKey
	}
	st := &r.States[0]
	nextCK, cipherKey, iv, err := stepSenderChainKey(st.ChainKey)
	if err != nil {
		return nil, err
	}
	ct, err := aesCBCEncrypt(cipherKey, iv, plaintext)
	if err != nil {
		return nil, err
	}
	msg := &SenderKeyMessage{
		ID:         st.ID,
		Iteration:  st.Iteration,
		Ciphertext: ct,
	}
	unsigned := msg.MarshalWithoutSig()
	sig, err := xeddsa.Sign(st.SigningPriv, unsigned)
	if err != nil {
		return nil, err
	}
	st.ChainKey = nextCK
	st.Iteration++
	return append(unsigned, sig[:]...), nil
}

// GroupDecrypt verifies the XEdDSA signature and decrypts an incoming "skmsg".
func (r *SenderKeyRecord) GroupDecrypt(raw []byte) ([]byte, error) {
	if r == nil || len(r.States) == 0 {
		return nil, ErrNoSenderKey
	}
	skm, err := UnmarshalSenderKeyMessage(raw)
	if err != nil {
		return nil, err
	}

	idx := -1
	for i := range r.States {
		if r.States[i].ID == skm.ID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("%w: key id %d", ErrNoSenderKey, skm.ID)
	}
	st := &r.States[idx]
	if !xeddsa.Verify(st.SigningPub, skm.RawWithoutSig, skm.Signature) {
		return nil, ErrInvalidSignature
	}

	var mk senderMsgKey
	if skm.Iteration < st.Iteration {
		var ok bool
		mk, ok = st.SkippedKeys[skm.Iteration]
		if !ok {
			return nil, fmt.Errorf("%w: sender iter %d < %d", ErrKeyTooOld, skm.Iteration, st.Iteration)
		}
		delete(st.SkippedKeys, skm.Iteration)
	} else {
		if skm.Iteration-st.Iteration > maxSkippedKeysPerChain {
			return nil, fmt.Errorf("signal: skipped too many group messages (%d)", skm.Iteration-st.Iteration)
		}
		for st.Iteration < skm.Iteration {
			nextCK, ck, iv, err := stepSenderChainKey(st.ChainKey)
			if err != nil {
				return nil, err
			}
			if st.SkippedKeys == nil {
				st.SkippedKeys = make(map[uint32]senderMsgKey)
			}
			st.SkippedKeys[st.Iteration] = senderMsgKey{CipherKey: ck, IV: iv}
			st.ChainKey = nextCK
			st.Iteration++
		}
		nextCK, ck, iv, err := stepSenderChainKey(st.ChainKey)
		if err != nil {
			return nil, err
		}
		mk = senderMsgKey{CipherKey: ck, IV: iv}
		st.ChainKey = nextCK
		st.Iteration++
	}

	return aesCBCDecrypt(mk.CipherKey, mk.IV, skm.Ciphertext)
}
