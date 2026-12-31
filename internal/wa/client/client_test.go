package client

import (
	"context"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"budgie/internal/store"
	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/transport"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
	"budgie/internal/wa/xeddsa"
)

type memPipe struct {
	rx     <-chan []byte
	tx     chan<- []byte
	closed chan struct{}
	once   sync.Once
}

func newMemPipes() (*memPipe, *memPipe) {
	a, b := make(chan []byte, 64), make(chan []byte, 64)
	return &memPipe{rx: b, tx: a, closed: make(chan struct{})},
		&memPipe{rx: a, tx: b, closed: make(chan struct{})}
}

func (p *memPipe) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case m := <-p.rx:
		return m, nil
	case <-p.closed:
		return nil, transport.ErrConnClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *memPipe) WriteMessage(ctx context.Context, d []byte) error {
	cp := append([]byte(nil), d...)
	select {
	case p.tx <- cp:
		return nil
	case <-p.closed:
		return transport.ErrConnClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *memPipe) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func makeTestCertChain(t *testing.T, rootKP xeddsa.KeyPair, serverStatic [32]byte) []byte {
	t.Helper()
	interKP, _ := xeddsa.GenerateKeyPair()
	interDet := (&wire.CertDetails{Serial: 1, IssuerSerial: 0, Key: interKP.Pub[:], NotBefore: 100, NotAfter: 2000000000}).Marshal()
	interSig, _ := xeddsa.Sign(rootKP.Priv, interDet)
	leafDet := (&wire.CertDetails{Serial: 2, IssuerSerial: 1, Key: serverStatic[:], NotBefore: 100, NotAfter: 2000000000}).Marshal()
	leafSig, _ := xeddsa.Sign(interKP.Priv, leafDet)
	return (&wire.CertChain{
		Intermediate: &wire.NoiseCertificate{Details: interDet, Signature: interSig[:]},
		Leaf:         &wire.NoiseCertificate{Details: leafDet, Signature: leafSig[:]},
	}).Marshal()
}

type mockServerSession struct {
	fc           *transport.FrameConn
	readAEAD     cipher.AEAD
	writeAEAD    cipher.AEAD
	readCounter  uint32
	writeCounter uint32
}

func acceptNoiseServer(ctx context.Context, raw transport.RawConn, serverStatic xeddsa.KeyPair, certChain []byte) (*mockServerSession, error) {
	first, err := raw.ReadMessage(ctx)
	if err != nil {
		return nil, err
	}
	hdrLen := len(transport.WAConnHeader)
	frameLen := int(first[hdrLen])<<16 | int(first[hdrLen+1])<<8 | int(first[hdrLen+2])
	helloRaw := first[hdrLen+3 : hdrLen+3+frameLen]
	hm, err := wire.UnmarshalHandshakeMessage(helloRaw)
	if err != nil || hm.ClientHello == nil {
		return nil, errors.New("bad client hello")
	}
	cEph, _ := xeddsa.ParseKey32(hm.ClientHello.Ephemeral)
	sEph, _ := xeddsa.GenerateKeyPair()

	snh := transport.NewNoiseState(transport.NoiseStartPattern, transport.WAConnHeader)
	snh.Authenticate(cEph[:])
	snh.Authenticate(sEph.Pub[:])
	_ = snh.MixDH(sEph.Priv, cEph)
	encStatic := snh.Encrypt(serverStatic.Pub[:])
	_ = snh.MixDH(serverStatic.Priv, cEph)
	encCert := snh.Encrypt(certChain)

	fc := transport.NewFrameConn(raw, nil)
	if err := fc.SendFrame(ctx, (&wire.HandshakeMessage{
		ServerHello: &wire.ServerHello{Ephemeral: sEph.Pub[:], Static: encStatic, Payload: encCert},
	}).Marshal()); err != nil {
		return nil, err
	}

	finFrame, err := fc.ReadFrame(ctx)
	if err != nil {
		return nil, err
	}
	finMsg, err := wire.UnmarshalHandshakeMessage(finFrame)
	if err != nil || finMsg.ClientFinish == nil {
		return nil, errors.New("bad client finish")
	}
	cStaticRaw, err := snh.Decrypt(finMsg.ClientFinish.Static)
	if err != nil {
		return nil, err
	}
	cStatic, _ := xeddsa.ParseKey32(cStaticRaw)
	_ = snh.MixDH(sEph.Priv, cStatic)
	if _, err := snh.Decrypt(finMsg.ClientFinish.Payload); err != nil {
		return nil, err
	}

	c2s, s2c, err := snh.Split()
	if err != nil {
		return nil, err
	}
	return &mockServerSession{fc: fc, readAEAD: c2s, writeAEAD: s2c}, nil
}

func (m *mockServerSession) sendNode(ctx context.Context, n waBinary.Node) error {
	raw, err := waBinary.Marshal(n)
	if err != nil {
		return err
	}
	var iv [12]byte
	binary.BigEndian.PutUint32(iv[8:], m.writeCounter)
	m.writeCounter++
	return m.fc.SendFrame(ctx, m.writeAEAD.Seal(nil, iv[:], raw, nil))
}

func (m *mockServerSession) readNode(ctx context.Context) (*waBinary.Node, error) {
	ct, err := m.fc.ReadFrame(ctx)
	if err != nil {
		return nil, err
	}
	var iv [12]byte
	binary.BigEndian.PutUint32(iv[8:], m.readCounter)
	m.readCounter++
	pt, err := m.readAEAD.Open(nil, iv[:], ct, nil)
	if err != nil {
		return nil, err
	}
	return waBinary.Unmarshal(pt)
}

func TestQRPairingADV515RestartAndPreKeyUpload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "pair.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rootKP, _ := xeddsa.GenerateKeyPair()
	serverStatic, _ := xeddsa.GenerateKeyPair()
	primaryAcctKP, _ := xeddsa.GenerateKeyPair()
	certChain := makeTestCertChain(t, rootKP, serverStatic.Pub)

	var dialCount atomic.Int32
	preKeysUploaded := make(chan int, 1)
	qrReceived := make(chan string, 1)
	pairedCh := make(chan EventPairSuccess, 1)
	connectedCh := make(chan EventConnected, 1)

	var cli *Client
	cli, err = New(ctx, Options{
		Store:           st,
		RootCertPub:     rootKP.Pub,
		PreKeyBatchSize: 5,
		Now:             func() time.Time { return time.Unix(1700000000, 0) },
		Dialer: func(dctx context.Context) (transport.RawConn, error) {
			n := dialCount.Add(1)
			cPipe, sPipe := newMemPipes()
			go func() {
				defer sPipe.Close()
				srv, err := acceptNoiseServer(dctx, sPipe, serverStatic, certChain)
				if err != nil {
					return
				}
				if n == 1 {
					// Session 1: QR pairing flow -> ADV verify -> 515 restart.
					_ = srv.sendNode(dctx, waBinary.Node{
						Tag:   "iq",
						Attrs: waBinary.Attrs{"id": "pair-1", "type": "set", "from": types.ServerJID},
						Content: []waBinary.Node{{
							Tag:     "pair-device",
							Content: []waBinary.Node{{Tag: "ref", Content: []byte("REF-TOKEN-123")}},
						}},
					})
					// Wait for ack of pair-device.
					_, _ = srv.readNode(dctx)

					// Build valid ADV signed identity signed by primary phone key.
					dev := cli.Device()
					advDet := (&wire.ADVDeviceIdentity{RawID: 77, Timestamp: 1700000000, KeyIndex: 1}).Marshal()
					acctMsg := concatSlices(advAccountSigPrefix, advDet, dev.IdentityKey.Pub[:])
					acctSig, _ := xeddsa.Sign(primaryAcctKP.Priv, acctMsg)
					signed := (&wire.ADVSignedDeviceIdentity{
						Details:             advDet,
						AccountSignatureKey: primaryAcctKP.Pub[:],
						AccountSignature:    acctSig[:],
					}).Marshal()
					mac := hmac.New(sha256.New, dev.ADVSecret)
					mac.Write(signed)
					hmacBytes := (&wire.ADVSignedDeviceIdentityHMAC{
						Details: signed,
						HMAC:    mac.Sum(nil),
					}).Marshal()

					_ = srv.sendNode(dctx, waBinary.Node{
						Tag:   "iq",
						Attrs: waBinary.Attrs{"id": "pair-ok", "type": "set", "from": types.ServerJID},
						Content: []waBinary.Node{{
							Tag: "pair-success",
							Content: []waBinary.Node{
								{Tag: "device", Attrs: waBinary.Attrs{
									"jid": types.NewADJID("15551234567", types.WhatsAppDomain, 2),
									"lid": types.NewADJID("999000111", types.LIDDomain, 2),
								}},
								{Tag: "platform", Attrs: waBinary.Attrs{"name": "smbi"}},
								{Tag: "device-identity", Content: hmacBytes},
							},
						}},
					})

					// Expect pair-device-sign reply, then send 515 restart!
					reply, err := srv.readNode(dctx)
					if err != nil || reply.Tag != "iq" {
						return
					}
					_ = srv.sendNode(dctx, waBinary.Node{
						Tag:   "stream:error",
						Attrs: waBinary.Attrs{"code": "515"},
					})
					return
				}

				// Session 2: Authenticated reconnect -> <success> -> prekey count=0 -> prekey upload -> <active/>!
				_ = srv.sendNode(dctx, waBinary.Node{Tag: "success"})
				for {
					req, err := srv.readNode(dctx)
					if err != nil {
						return
					}
					if req.Tag == "iq" && req.AttrString("xmlns") == "passive" {
						_ = srv.sendNode(dctx, waBinary.Node{
							Tag:   "iq",
							Attrs: waBinary.Attrs{"id": req.AttrString("id"), "type": "result", "from": types.ServerJID},
						})
					} else if req.Tag == "iq" && req.AttrString("xmlns") == "encrypt" {
						if req.AttrString("type") == "get" {
							_ = srv.sendNode(dctx, waBinary.Node{
								Tag:     "iq",
								Attrs:   waBinary.Attrs{"id": req.AttrString("id"), "type": "result", "from": types.ServerJID},
								Content: []waBinary.Node{{Tag: "count", Attrs: waBinary.Attrs{"value": "0"}}},
							})
						} else if req.AttrString("type") == "set" {
							listNode, _ := req.ChildByTag("list")
							preKeysUploaded <- len(listNode.ChildrenByTag("key"))
							_ = srv.sendNode(dctx, waBinary.Node{
								Tag:   "iq",
								Attrs: waBinary.Attrs{"id": req.AttrString("id"), "type": "result", "from": types.ServerJID},
							})
						}
					}
				}
			}()
			return cPipe, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	cli.AddEventHandler(func(evt any) {
		switch e := evt.(type) {
		case EventQR:
			if len(e.Codes) > 0 {
				qrReceived <- e.Codes[0]
			}
		case EventPairSuccess:
			pairedCh <- e
		case EventConnected:
			connectedCh <- e
		}
	})

	if err := cli.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer cli.Disconnect()

	qr := <-qrReceived
	if !strings.HasPrefix(qr, "https://wa.me/settings/linked_devices#REF-TOKEN-123,") {
		t.Fatalf("unexpected QR payload: %q", qr)
	}
	ps := <-pairedCh
	if ps.JID.String() != "15551234567:2@s.whatsapp.net" {
		t.Fatalf("unexpected paired JID: %s", ps.JID)
	}
	connEvt := <-connectedCh
	if connEvt.JID.String() != "15551234567:2@s.whatsapp.net" {
		t.Fatalf("unexpected connected JID: %s", connEvt.JID)
	}
	uploaded := <-preKeysUploaded
	if uploaded != 5 {
		t.Fatalf("uploaded prekeys = %d, want 5", uploaded)
	}

	// Verify credentials were persisted durably to pure-Go SQLite.
	reloaded, err := st.LoadDevice(ctx)
	if err != nil || reloaded.JID != "15551234567:2@s.whatsapp.net" {
		t.Fatalf("reloaded device mismatch: %+v, err=%v", reloaded, err)
	}
}
