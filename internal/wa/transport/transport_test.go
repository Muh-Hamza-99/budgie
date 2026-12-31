package transport

import (
	"bytes"
	"context"
	"crypto/cipher"
	"errors"
	"sync"
	"testing"
	"time"

	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
	"budgie/internal/wa/xeddsa"
)

// pipeConn implements RawConn over in-memory channels for fast deterministic tests.
type pipeConn struct {
	rx     <-chan []byte
	tx     chan<- []byte
	closed chan struct{}
	once   sync.Once
}

func newPipePair() (*pipeConn, *pipeConn) {
	c2s := make(chan []byte, 32)
	s2c := make(chan []byte, 32)
	return &pipeConn{rx: s2c, tx: c2s, closed: make(chan struct{})},
		&pipeConn{rx: c2s, tx: s2c, closed: make(chan struct{})}
}

func (p *pipeConn) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case msg, ok := <-p.rx:
		if !ok {
			return nil, ErrConnClosed
		}
		return msg, nil
	case <-p.closed:
		return nil, ErrConnClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *pipeConn) WriteMessage(ctx context.Context, data []byte) error {
	cp := append([]byte(nil), data...)
	select {
	case p.tx <- cp:
		return nil
	case <-p.closed:
		return ErrConnClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *pipeConn) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

// buildMockCertChain signs intermediate -> leaf NoiseCertificate using rootKP.
func buildMockCertChain(t *testing.T, rootKP xeddsa.KeyPair, serverStatic [32]byte, notBefore, notAfter uint64) []byte {
	t.Helper()
	interKP, err := xeddsa.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	interDet := (&wire.CertDetails{
		Serial:       10,
		IssuerSerial: WACertIssuerSerial,
		Key:          interKP.Pub[:],
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}).Marshal()
	interSig, err := xeddsa.Sign(rootKP.Priv, interDet)
	if err != nil {
		t.Fatal(err)
	}

	leafDet := (&wire.CertDetails{
		Serial:       11,
		IssuerSerial: 10,
		Key:          serverStatic[:],
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}).Marshal()
	leafSig, err := xeddsa.Sign(interKP.Priv, leafDet)
	if err != nil {
		t.Fatal(err)
	}

	return (&wire.CertChain{
		Intermediate: &wire.NoiseCertificate{Details: interDet, Signature: interSig[:]},
		Leaf:         &wire.NoiseCertificate{Details: leafDet, Signature: leafSig[:]},
	}).Marshal()
}

func TestNoiseXXHandshakeAndEncryptedIQExchange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rootKP, _ := xeddsa.GenerateKeyPair()
	serverStatic, _ := xeddsa.GenerateKeyPair()
	clientStatic, _ := xeddsa.GenerateKeyPair()
	now := time.Unix(1700000000, 0)
	certChain := buildMockCertChain(t, rootKP, serverStatic.Pub, 1699990000, 1700010000)

	cRaw, sRaw := newPipePair()

	// Mock WhatsApp Noise_XX Server goroutine.
	serverErr := make(chan error, 1)
	go func() {
		defer sRaw.Close()
		// Read first raw message containing WA\x06\x03 header + 3-byte length + ClientHello.
		first, err := sRaw.ReadMessage(ctx)
		if err != nil {
			serverErr <- err
			return
		}
		if !bytes.HasPrefix(first, WAConnHeader) {
			serverErr <- errors.New("missing WA header")
			return
		}
		hdrLen := len(WAConnHeader)
		frameLen := int(first[hdrLen])<<16 | int(first[hdrLen+1])<<8 | int(first[hdrLen+2])
		helloRaw := first[hdrLen+3 : hdrLen+3+frameLen]

		hm, err := wire.UnmarshalHandshakeMessage(helloRaw)
		if err != nil || hm.ClientHello == nil {
			serverErr <- errors.New("bad client hello")
			return
		}
		clientEph, _ := xeddsa.ParseKey32(hm.ClientHello.Ephemeral)

		serverEph, _ := xeddsa.GenerateKeyPair()
		snh := NewNoiseState(NoiseStartPattern, WAConnHeader)
		snh.Authenticate(clientEph[:])
		snh.Authenticate(serverEph.Pub[:])
		_ = snh.MixDH(serverEph.Priv, clientEph)
		encStatic := snh.Encrypt(serverStatic.Pub[:])
		_ = snh.MixDH(serverStatic.Priv, clientEph)
		encCert := snh.Encrypt(certChain)

		shBytes := (&wire.HandshakeMessage{
			ServerHello: &wire.ServerHello{
				Ephemeral: serverEph.Pub[:],
				Static:    encStatic,
				Payload:   encCert,
			},
		}).Marshal()
		sFC := NewFrameConn(sRaw, nil)
		if err := sFC.SendFrame(ctx, shBytes); err != nil {
			serverErr <- err
			return
		}

		// Read ClientFinish.
		finFrame, err := sFC.ReadFrame(ctx)
		if err != nil {
			serverErr <- err
			return
		}
		finMsg, err := wire.UnmarshalHandshakeMessage(finFrame)
		if err != nil || finMsg.ClientFinish == nil {
			serverErr <- errors.New("bad client finish")
			return
		}
		cStaticBytes, err := snh.Decrypt(finMsg.ClientFinish.Static)
		if err != nil {
			serverErr <- err
			return
		}
		cStatic, _ := xeddsa.ParseKey32(cStaticBytes)
		if !bytes.Equal(cStatic[:], clientStatic.Pub[:]) {
			serverErr <- errors.New("client static key mismatch")
			return
		}
		_ = snh.MixDH(serverEph.Priv, cStatic)
		if _, err := snh.Decrypt(finMsg.ClientFinish.Payload); err != nil {
			serverErr <- err
			return
		}

		// Split: note client's write key == server's read key and vice versa.
		c2sAEAD, s2cAEAD, err := snh.Split()
		if err != nil {
			serverErr <- err
			return
		}

		// Handle one encrypted IQ ping from client and reply with result.
		var rCnt, wCnt uint32
		readNode := func(aead cipher.AEAD) (*waBinary.Node, error) {
			ct, err := sFC.ReadFrame(ctx)
			if err != nil {
				return nil, err
			}
			iv := makeIV(rCnt)
			rCnt++
			pt, err := aead.Open(nil, iv[:], ct, nil)
			if err != nil {
				return nil, err
			}
			return waBinary.Unmarshal(pt)
		}
		writeNode := func(aead cipher.AEAD, n waBinary.Node) error {
			raw, err := waBinary.Marshal(n)
			if err != nil {
				return err
			}
			iv := makeIV(wCnt)
			wCnt++
			return sFC.SendFrame(ctx, aead.Seal(nil, iv[:], raw, nil))
		}

		req, err := readNode(c2sAEAD)
		if err != nil {
			serverErr <- err
			return
		}
		if req.Tag != "iq" || req.AttrString("xmlns") != "w:p" {
			serverErr <- errors.New("expected ping iq")
			return
		}
		err = writeNode(s2cAEAD, waBinary.Node{
			Tag:   "iq",
			Attrs: waBinary.Attrs{"id": req.AttrString("id"), "type": "result", "from": types.ServerJID},
		})
		serverErr <- err
	}()

	nc, err := PerformClientHandshake(ctx, cRaw, HandshakeConfig{
		NoiseKey: clientStatic,
		ClientPayload: &wire.ClientPayload{
			ConnectType:   1,
			ConnectReason: 1,
		},
		RootCertPub: rootKP.Pub,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("PerformClientHandshake: %v", err)
	}
	defer nc.Close()

	nc.StartReadLoop(ctx, nil, nil)

	resp, err := nc.SendIQ(ctx, waBinary.Node{
		Tag:     "iq",
		Attrs:   waBinary.Attrs{"type": "get", "xmlns": "w:p", "to": types.ServerJID},
		Content: []waBinary.Node{{Tag: "ping"}},
	})
	if err != nil {
		t.Fatalf("SendIQ ping: %v", err)
	}
	if resp.AttrString("type") != "result" {
		t.Fatalf("unexpected IQ response: %+v", resp)
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("mock server error: %v", err)
	}
}

func TestVerifyServerCertRejectsExpiredOrWrongRoot(t *testing.T) {
	rootKP, _ := xeddsa.GenerateKeyPair()
	wrongRoot, _ := xeddsa.GenerateKeyPair()
	serverStatic, _ := xeddsa.GenerateKeyPair()
	certChain := buildMockCertChain(t, rootKP, serverStatic.Pub, 1700000000, 1700001000)

	if err := VerifyServerCert(certChain, serverStatic.Pub[:], rootKP.Pub, time.Unix(1700000500, 0)); err != nil {
		t.Fatalf("valid cert rejected: %v", err)
	}
	if err := VerifyServerCert(certChain, serverStatic.Pub[:], wrongRoot.Pub, time.Unix(1700000500, 0)); err == nil {
		t.Fatal("expected error for wrong root pubkey")
	}
	if err := VerifyServerCert(certChain, serverStatic.Pub[:], rootKP.Pub, time.Unix(1700002000, 0)); err == nil {
		t.Fatal("expected error for expired cert")
	}
}
