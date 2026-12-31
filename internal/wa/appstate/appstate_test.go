package appstate

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"testing"

	"budgie/internal/wa/wire"
)

func TestLTHashAddSubtractIsInvertibleAndOrderIndependent(t *testing.T) {
	zero := make([]byte, LTHashSize)
	a := bytes.Repeat([]byte{0x11}, 32)
	b := bytes.Repeat([]byte{0x22}, 32)

	h1 := LTHashSubtractThenAdd(zero, nil, [][]byte{a, b})
	h2 := LTHashSubtractThenAdd(zero, nil, [][]byte{b, a})
	if !bytes.Equal(h1, h2) {
		t.Fatal("LTHash must be commutative")
	}

	back := LTHashSubtractThenAdd(h1, [][]byte{a, b}, nil)
	if !bytes.Equal(back, zero) {
		t.Fatal("subtracting added elements must return to zero")
	}
}

func TestDecryptMutationPinAction(t *testing.T) {
	keyData := bytes.Repeat([]byte{0x42}, 32)
	keyID := []byte{0, 1, 2, 3, 4, 5}
	ek, err := ExpandKeys(keyData)
	if err != nil {
		t.Fatal(err)
	}

	indexJSON := []byte(`["pin_v1","15551234567@s.whatsapp.net"]`)
	var pinSub []byte
	pinSub = wire.AppendBool(pinSub, 1, true)
	var actionVal []byte
	actionVal = wire.AppendInt64(actionVal, 1, 1700000100000)
	actionVal = wire.AppendBytes(actionVal, 5, pinSub)

	var sad []byte
	sad = wire.AppendBytes(sad, 1, indexJSON)
	sad = wire.AppendBytes(sad, 2, actionVal)

	// PKCS#7 pad + AES-256-CBC encrypt with IV.
	padLen := aes.BlockSize - (len(sad) % aes.BlockSize)
	padded := append(append([]byte(nil), sad...), bytes.Repeat([]byte{byte(padLen)}, padLen)...)
	iv := bytes.Repeat([]byte{0x09}, aes.BlockSize)
	block, _ := aes.NewCipher(ek.ValueEncKey[:])
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)

	ivAndCT := append(append([]byte(nil), iv...), ct...)
	valMAC := ComputeValueMAC(wire.SyncdOpSet, ivAndCT, keyID, ek.ValueMACKey)
	valueBlob := append(ivAndCT, valMAC[:]...)

	ih := hmac.New(sha256.New, ek.IndexKey[:])
	ih.Write(indexJSON)

	mut := wire.SyncdMutation{
		Operation: wire.SyncdOpSet,
		Record: wire.SyncdRecord{
			IndexMAC: ih.Sum(nil),
			Value:    valueBlob,
			KeyID:    keyID,
		},
	}

	dm, err := DecryptMutation(keyData, mut)
	if err != nil {
		t.Fatalf("DecryptMutation: %v", err)
	}
	if len(dm.Index) != 2 || dm.Index[0] != "pin_v1" || dm.Pinned == nil || !*dm.Pinned {
		t.Fatalf("unexpected decoded mutation: %+v", dm)
	}
}
