package transport

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/wire"
	"budgie/internal/wa/xeddsa"
)

// HandshakeConfig configures a Noise_XX client handshake.
type HandshakeConfig struct {
	NoiseKey      xeddsa.KeyPair
	ClientPayload *wire.ClientPayload
	RoutingInfo   []byte
	RootCertPub   [32]byte // defaults to WACertPubKey when zero
	Now           func() time.Time
}

// NoiseConn is an authenticated, encrypted WhatsApp stanza transport supporting
// async node delivery and correlated IQ request/response calls.
type NoiseConn struct {
	fc        *FrameConn
	writeAEAD cipher.AEAD
	readAEAD  cipher.AEAD

	writeMu      sync.Mutex
	writeCounter uint32

	readCounter uint32

	waitersMu sync.Mutex
	waiters   map[string]chan *waBinary.Node

	iqSeq  atomic.Uint64
	closed atomic.Bool
	cancel context.CancelFunc
	done   chan struct{}
}

// BuildConnHeader constructs the initial protocol header, prefixing edge routing if present.
func BuildConnHeader(routingInfo []byte) []byte {
	if len(routingInfo) == 0 {
		out := make([]byte, len(WAConnHeader))
		copy(out, WAConnHeader)
		return out
	}
	hdr := make([]byte, 0, 7+len(routingInfo)+len(WAConnHeader))
	hdr = append(hdr, 'E', 'D', 0, 1)
	n := len(routingInfo)
	hdr = append(hdr, byte(n>>16), byte(n>>8), byte(n))
	hdr = append(hdr, routingInfo...)
	hdr = append(hdr, WAConnHeader...)
	return hdr
}

// PerformClientHandshake executes Noise_XX_25519_AESGCM_SHA256 over raw and returns a live NoiseConn.
func PerformClientHandshake(ctx context.Context, raw RawConn, cfg HandshakeConfig) (*NoiseConn, error) {
	if cfg.ClientPayload == nil {
		return nil, errors.New("transport: nil ClientPayload")
	}
	rootPub := cfg.RootCertPub
	if rootPub == ([32]byte{}) {
		rootPub = WACertPubKey
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	ephemeral, err := xeddsa.GenerateKeyPair()
	if err != nil {
		return nil, err
	}

	// Note: Noise authenticates WAConnHeader (4 bytes), even when edge routing wraps the wire header.
	fc := NewFrameConn(raw, BuildConnHeader(cfg.RoutingInfo))
	nh := NewNoiseState(NoiseStartPattern, WAConnHeader)
	nh.Authenticate(ephemeral.Pub[:])

	// 1. Send ClientHello.
	helloBytes := (&wire.HandshakeMessage{
		ClientHello: &wire.ClientHello{Ephemeral: ephemeral.Pub[:]},
	}).Marshal()
	if err := fc.SendFrame(ctx, helloBytes); err != nil {
		return nil, fmt.Errorf("send client hello: %w", err)
	}

	// 2. Receive ServerHello.
	hctx, cancelTimeout := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancelTimeout()
	respFrame, err := fc.ReadFrame(hctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrHandshakeTimeout
		}
		return nil, fmt.Errorf("read server hello: %w", err)
	}
	respMsg, err := wire.UnmarshalHandshakeMessage(respFrame)
	if err != nil || respMsg.ServerHello == nil {
		return nil, fmt.Errorf("invalid server hello: %w", err)
	}
	sh := respMsg.ServerHello
	serverEph, err := xeddsa.ParseKey32(sh.Ephemeral)
	if err != nil {
		return nil, fmt.Errorf("invalid server ephemeral: %w", err)
	}

	nh.Authenticate(serverEph[:])
	if err := nh.MixDH(ephemeral.Priv, serverEph); err != nil {
		return nil, err
	}
	staticPlain, err := nh.Decrypt(sh.Static)
	if err != nil {
		return nil, fmt.Errorf("decrypt server static: %w", err)
	}
	serverStatic, err := xeddsa.ParseKey32(staticPlain)
	if err != nil {
		return nil, fmt.Errorf("invalid server static: %w", err)
	}
	if err := nh.MixDH(ephemeral.Priv, serverStatic); err != nil {
		return nil, err
	}
	certPlain, err := nh.Decrypt(sh.Payload)
	if err != nil {
		return nil, fmt.Errorf("decrypt server cert: %w", err)
	}
	if err := VerifyServerCert(certPlain, serverStatic[:], rootPub, nowFn()); err != nil {
		return nil, err
	}

	// 3. Send ClientFinish.
	encStatic := nh.Encrypt(cfg.NoiseKey.Pub[:])
	if err := nh.MixDH(cfg.NoiseKey.Priv, serverEph); err != nil {
		return nil, err
	}
	encPayload := nh.Encrypt(cfg.ClientPayload.Marshal())
	finishBytes := (&wire.HandshakeMessage{
		ClientFinish: &wire.ClientFinish{
			Static:  encStatic,
			Payload: encPayload,
		},
	}).Marshal()
	if err := fc.SendFrame(ctx, finishBytes); err != nil {
		return nil, fmt.Errorf("send client finish: %w", err)
	}

	writeAEAD, readAEAD, err := nh.Split()
	if err != nil {
		return nil, err
	}

	return &NoiseConn{
		fc:        fc,
		writeAEAD: writeAEAD,
		readAEAD:  readAEAD,
		waiters:   make(map[string]chan *waBinary.Node),
		done:      make(chan struct{}),
	}, nil
}

// StartReadLoop begins decrypting frames, routing IQ responses to waiters and all other
// stanzas to onNode. Calls onClose once when the connection terminates.
func (nc *NoiseConn) StartReadLoop(ctx context.Context, onNode func(*waBinary.Node), onClose func(error)) {
	nc.StartReadLoopWithLogger(ctx, nil, onNode, onClose)
}

func (nc *NoiseConn) StartReadLoopWithLogger(ctx context.Context, logger *log.Logger, onNode func(*waBinary.Node), onClose func(error)) {
	loopCtx, cancel := context.WithCancel(ctx)
	nc.cancel = cancel
	go func() {
		defer close(nc.done)
		defer nc.failAllWaiters()
		for {
			ct, err := nc.fc.ReadFrame(loopCtx)
			if err != nil {
				if onClose != nil {
					onClose(err)
				}
				return
			}
			iv := makeIV(nc.readCounter)
			nc.readCounter++
			pt, err := nc.readAEAD.Open(ct[:0], iv[:], ct, nil)
			if err != nil {
				if onClose != nil {
					onClose(fmt.Errorf("noise decrypt frame: %w", err))
				}
				return
			}
			node, err := waBinary.Unmarshal(pt)
			if err != nil {
				if logger != nil {
					logger.Printf("binary xml unmarshal error (len=%d): %v", len(pt), err)
				}
				continue
			}
			if id := node.AttrString("id"); id != "" && nc.deliverWaiter(id, node) {
				continue
			}
			if onNode != nil {
				onNode(node)
			}
		}
	}()
}

// SendNode marshals a Binary XML node, encrypts it with AES-256-GCM, and writes it to the socket.
func (nc *NoiseConn) SendNode(ctx context.Context, n waBinary.Node) error {
	if nc.closed.Load() {
		return ErrConnClosed
	}
	raw, err := waBinary.Marshal(n)
	if err != nil {
		return err
	}
	nc.writeMu.Lock()
	defer nc.writeMu.Unlock()
	if nc.closed.Load() {
		return ErrConnClosed
	}
	iv := makeIV(nc.writeCounter)
	nc.writeCounter++
	ct := nc.writeAEAD.Seal(nil, iv[:], raw, nil)
	return nc.fc.SendFrame(ctx, ct)
}

// SendIQ sends an <iq> node with an auto-generated ID (if missing) and awaits the matching response.
func (nc *NoiseConn) SendIQ(ctx context.Context, n waBinary.Node) (*waBinary.Node, error) {
	if n.Attrs == nil {
		n.Attrs = waBinary.Attrs{}
	}
	id := n.AttrString("id")
	if id == "" {
		id = fmt.Sprintf("bg-%d", nc.iqSeq.Add(1))
		n.Attrs["id"] = id
	}
	ch := make(chan *waBinary.Node, 1)
	nc.waitersMu.Lock()
	nc.waiters[id] = ch
	nc.waitersMu.Unlock()
	defer func() {
		nc.waitersMu.Lock()
		delete(nc.waiters, id)
		nc.waitersMu.Unlock()
	}()

	if err := nc.SendNode(ctx, n); err != nil {
		return nil, err
	}
	select {
	case resp, ok := <-ch:
		if !ok || resp == nil {
			return nil, ErrConnClosed
		}
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (nc *NoiseConn) deliverWaiter(id string, n *waBinary.Node) bool {
	nc.waitersMu.Lock()
	ch, ok := nc.waiters[id]
	if ok {
		delete(nc.waiters, id)
	}
	nc.waitersMu.Unlock()
	if ok {
		ch <- n
		return true
	}
	return false
}

func (nc *NoiseConn) failAllWaiters() {
	nc.waitersMu.Lock()
	for id, ch := range nc.waiters {
		close(ch)
		delete(nc.waiters, id)
	}
	nc.waitersMu.Unlock()
}

// Close closes the underlying transport and stops the read loop.
func (nc *NoiseConn) Close() error {
	if nc.closed.CompareAndSwap(false, true) {
		if nc.cancel != nil {
			nc.cancel()
		}
		err := nc.fc.Close()
		nc.failAllWaiters()
		return err
	}
	return nil
}
