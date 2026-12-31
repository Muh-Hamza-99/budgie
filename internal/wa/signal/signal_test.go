package signal

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"budgie/internal/store"
	"budgie/internal/wa/xeddsa"
)

func makeLocalIdentity(t *testing.T, regID uint32) (LocalIdentity, PreKeyBundle, [32]byte) {
	t.Helper()
	ik, err := xeddsa.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	spk, err := xeddsa.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	spkSig, err := xeddsa.Sign(ik.Priv, encodeDJBPub(spk.Pub))
	if err != nil {
		t.Fatal(err)
	}
	opk, err := xeddsa.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	local := LocalIdentity{
		RegistrationID: regID,
		IdentityKey:    ik,
		SignedPreKeyID: 7,
		SignedPreKey:   spk,
	}
	bundle := PreKeyBundle{
		RegistrationID:  regID,
		IdentityKey:     ik.Pub,
		SignedPreKeyID:  7,
		SignedPreKey:    spk.Pub,
		SignedPreKeySig: spkSig,
		PreKeyID:        42,
		PreKey:          opk.Pub,
		HasPreKey:       true,
	}
	return local, bundle, opk.Priv
}

func TestX3DHDoubleRatchetOutOfOrderAndSQLiteReload(t *testing.T) {
	aliceID, _, _ := makeLocalIdentity(t, 1001)
	bobID, bobBundle, bobOPKPriv := makeLocalIdentity(t, 2002)

	aliceSess, err := InitSessionFromBundle(aliceID, bobBundle)
	if err != nil {
		t.Fatalf("InitSessionFromBundle: %v", err)
	}

	// Alice sends 3 initial pkmsg frames before Bob replies (test out-of-order too).
	typ1, ct1, err := aliceSess.Encrypt(PadMessage([]byte("hello bob #1")))
	if err != nil || typ1 != "pkmsg" || ct1[0] != VersionByte {
		t.Fatalf("Encrypt #1: type=%q err=%v", typ1, err)
	}
	_, ct2, err := aliceSess.Encrypt(PadMessage([]byte("hello bob #2")))
	if err != nil {
		t.Fatal(err)
	}
	_, ct3, err := aliceSess.Encrypt(PadMessage([]byte("hello bob #3")))
	if err != nil {
		t.Fatal(err)
	}

	// Bob receives #3 first (skipping #1 and #2), then #1, then #2!
	lookupOPK := func(id uint32) ([32]byte, bool, error) {
		if id == 42 {
			return bobOPKPriv, true, nil
		}
		return [32]byte{}, false, nil
	}
	bobSess, pt3, usedID, used, err := DecryptPreKeyMessage(nil, bobID, ct3, lookupOPK)
	if err != nil || !used || usedID != 42 {
		t.Fatalf("DecryptPreKeyMessage #3: err=%v used=%v id=%d", err, used, usedID)
	}
	u3, err := UnpadMessage(pt3)
	if err != nil || string(u3) != "hello bob #3" {
		t.Fatalf("msg #3 = %q, err=%v", u3, err)
	}

	// Persist Bob's session to real pure-Go SQLite store and reload it!
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "sig.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rawRec, err := bobSess.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSession(context.Background(), "alice.0", rawRec); err != nil {
		t.Fatal(err)
	}
	loadedRaw, err := db.GetSession(context.Background(), "alice.0")
	if err != nil {
		t.Fatal(err)
	}
	bobSess, err = UnmarshalSessionRecord(loadedRaw)
	if err != nil {
		t.Fatal(err)
	}

	// Now Bob receives out-of-order #1 and #2 using skipped keys restored from SQLite.
	bobSess, pt1, _, _, err := DecryptPreKeyMessage(bobSess, bobID, ct1, lookupOPK)
	if err != nil {
		t.Fatalf("DecryptPreKeyMessage #1: %v", err)
	}
	if u1, _ := UnpadMessage(pt1); string(u1) != "hello bob #1" {
		t.Fatalf("msg #1 = %q", u1)
	}
	bobSess, pt2, _, _, err := DecryptPreKeyMessage(bobSess, bobID, ct2, lookupOPK)
	if err != nil {
		t.Fatalf("DecryptPreKeyMessage #2: %v", err)
	}
	if u2, _ := UnpadMessage(pt2); string(u2) != "hello bob #2" {
		t.Fatalf("msg #2 = %q", u2)
	}

	// Bob replies (switches to "msg" and performs DH ratchet turn).
	bTyp, bCt, err := bobSess.Encrypt(PadMessage([]byte("hey alice, loud and clear")))
	if err != nil || bTyp != "msg" {
		t.Fatalf("Bob Encrypt: type=%q err=%v", bTyp, err)
	}
	aPt, err := aliceSess.DecryptWhisperMessage(bCt)
	if err != nil {
		t.Fatalf("Alice DecryptWhisperMessage: %v", err)
	}
	if ua, _ := UnpadMessage(aPt); string(ua) != "hey alice, loud and clear" {
		t.Fatalf("Alice got %q", ua)
	}

	// Alice replies again: PendingPreKey must now be cleared, so type is "msg".
	aTyp2, aCt2, err := aliceSess.Encrypt(PadMessage([]byte("ratchet turn 2")))
	if err != nil || aTyp2 != "msg" {
		t.Fatalf("Alice Encrypt #2: type=%q err=%v", aTyp2, err)
	}
	bPt2, err := bobSess.DecryptWhisperMessage(aCt2)
	if err != nil {
		t.Fatalf("Bob Decrypt #2: %v", err)
	}
	if ub, _ := UnpadMessage(bPt2); string(ub) != "ratchet turn 2" {
		t.Fatalf("Bob got %q", ub)
	}
}

func TestGroupSenderKeysMultiMemberAndOutOfOrder(t *testing.T) {
	senderRec, dist, err := CreateSenderKey()
	if err != nil {
		t.Fatalf("CreateSenderKey: %v", err)
	}
	distRaw := dist.Marshal()

	// 4 receivers ingest the distribution message.
	receivers := make([]*SenderKeyRecord, 4)
	for i := range receivers {
		r, err := ProcessSenderKeyDistribution(nil, distRaw)
		if err != nil {
			t.Fatalf("ProcessSenderKeyDistribution %d: %v", i, err)
		}
		receivers[i] = r
	}

	m0, err := senderRec.GroupEncrypt(PadMessage([]byte("group msg 0")))
	if err != nil {
		t.Fatal(err)
	}
	m1, err := senderRec.GroupEncrypt(PadMessage([]byte("group msg 1")))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := senderRec.GroupEncrypt(PadMessage([]byte("group msg 2")))
	if err != nil {
		t.Fatal(err)
	}

	// Deliver out of order (m2, m0, m1) to every group member.
	for i, r := range receivers {
		for _, tc := range []struct {
			ct   []byte
			want string
		}{{m2, "group msg 2"}, {m0, "group msg 0"}, {m1, "group msg 1"}} {
			pt, err := r.GroupDecrypt(tc.ct)
			if err != nil {
				t.Fatalf("member %d decrypt %q: %v", i, tc.want, err)
			}
			unpadded, err := UnpadMessage(pt)
			if err != nil || string(unpadded) != tc.want {
				t.Fatalf("member %d got %q, want %q", i, unpadded, tc.want)
			}
		}
	}

	// Tampered signature must fail.
	tampered := bytes.Clone(m2)
	tampered[len(tampered)-1] ^= 0xFF
	if _, err := receivers[0].GroupDecrypt(tampered); err == nil {
		t.Fatal("expected signature verification failure")
	}
}
