package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"budgie/internal/store"
	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/signal"
	"budgie/internal/wa/transport"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
)

// Typed protocol events emitted by Client.
type (
	EventQR struct {
		Codes []string
	}
	EventPairSuccess struct {
		JID      types.JID
		LID      types.JID
		Platform string
	}
	EventPairError struct {
		Err error
	}
	EventConnected struct {
		JID types.JID
	}
	EventDisconnected struct {
		Err error
	}
	EventLoggedOut struct {
		Reason string
	}
	EventStreamReplaced struct{}
	EventMessage        struct {
		ID          string
		ChatJID     types.JID
		SenderJID   types.JID
		Timestamp   int64
		PushName    string
		IsFromMe    bool
		Message     *wire.Message
	}
	EventReceipt struct {
		ChatJID    types.JID
		SenderJID  types.JID
		MessageIDs []string
		Status     string // "delivered" | "read" | "played"
		Timestamp  int64
	}
	EventChatPresence struct {
		ChatJID   types.JID
		SenderJID types.JID
		State     string // "composing" | "paused"
	}
	EventHistorySync struct {
		Notification *wire.HistorySyncNotification
	}
	EventRawNode struct {
		Node *waBinary.Node
	}
)

// Options configures a WhatsApp Multi-Device Client.
type Options struct {
	Store             *store.Store
	Dialer            func(ctx context.Context) (transport.RawConn, error)
	HTTPClient        *http.Client
	RootCertPub       [32]byte
	KeepaliveInterval time.Duration
	PreKeyBatchSize   int
	Logger            *log.Logger
	Now               func() time.Time
}

// Client is Budgie's from-scratch WhatsApp Multi-Device protocol client.
type Client struct {
	store             *store.Store
	device            *Device
	dialer            func(ctx context.Context) (transport.RawConn, error)
	httpClient        *http.Client
	rootCertPub       [32]byte
	keepaliveInterval time.Duration
	preKeyBatchSize   int
	logger            *log.Logger
	nowFn             func() time.Time

	mu        sync.RWMutex
	conn      *transport.NoiseConn
	connected atomic.Bool
	handlers  []func(any)

	runMu     sync.Mutex
	runCancel context.CancelFunc
	runDone   chan struct{}

	recentMu   sync.RWMutex
	recentMsgs map[string]cachedSentMsg

	// Optional hooks for testing.
	onMessageNode func(context.Context, *waBinary.Node)
	sendNodeHook  func(context.Context, waBinary.Node) error
	sendIQHook    func(context.Context, waBinary.Node) (*waBinary.Node, error)
}

type cachedSentMsg struct {
	chatJID types.JID
	msg     *wire.Message
}

// New creates a Client backed by st, loading or generating the local Device identity.
func New(ctx context.Context, opts Options) (*Client, error) {
	if opts.Store == nil {
		return nil, errors.New("wa client: Store is required")
	}
	dev, err := LoadOrCreateDevice(ctx, opts.Store)
	if err != nil {
		return nil, err
	}
	httpCli := opts.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 30 * time.Second}
	}
	dialer := opts.Dialer
	if dialer == nil {
		dialer = func(dctx context.Context) (transport.RawConn, error) {
			return transport.DialWebSocket(dctx, transport.WhatsAppWSURL, httpCli)
		}
	}
	keepalive := opts.KeepaliveInterval
	if keepalive <= 0 {
		keepalive = 25 * time.Second
	}
	pkBatch := opts.PreKeyBatchSize
	if pkBatch <= 0 {
		pkBatch = DefaultPreKeyBatch
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	return &Client{
		store:             opts.Store,
		device:            dev,
		dialer:            dialer,
		httpClient:        httpCli,
		rootCertPub:       opts.RootCertPub,
		keepaliveInterval: keepalive,
		preKeyBatchSize:   pkBatch,
		logger:            logger,
		nowFn:             nowFn,
		recentMsgs:        make(map[string]cachedSentMsg, 64),
	}, nil
}

// AddEventHandler registers a callback receiving typed protocol events.
func (c *Client) AddEventHandler(fn func(any)) {
	c.mu.Lock()
	c.handlers = append(c.handlers, fn)
	c.mu.Unlock()
}

func (c *Client) emit(evt any) {
	c.mu.RLock()
	hs := make([]func(any), len(c.handlers))
	copy(hs, c.handlers)
	c.mu.RUnlock()
	for _, fn := range hs {
		fn(evt)
	}
}

func (c *Client) Device() *Device {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.device
}

func (c *Client) LocalSignalIdentity() signal.LocalIdentity {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return signal.LocalIdentity{
		RegistrationID: c.device.RegistrationID,
		IdentityKey:    c.device.IdentityKey,
		SignedPreKeyID: c.device.SignedPreKeyID,
		SignedPreKey:   c.device.SignedPreKey,
	}
}

func (c *Client) IsConnected() bool { return c.connected.Load() }

// Connect starts the persistent connection & auto-reconnect loop in the background.
func (c *Client) Connect(ctx context.Context) error {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	if c.runCancel != nil {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.runCancel = cancel
	c.runDone = make(chan struct{})
	go c.connectionLoop(runCtx, c.runDone)
	return nil
}

// Disconnect terminates the active connection and stops auto-reconnect.
func (c *Client) Disconnect() {
	c.runMu.Lock()
	cancel := c.runCancel
	done := c.runDone
	c.runCancel = nil
	c.runDone = nil
	c.runMu.Unlock()

	if cancel != nil {
		cancel()
	}
	c.closeCurrentConn()
	if done != nil {
		<-done
	}
}

// Logout unlinks the device on WhatsApp servers (if connected) and clears local credentials.
func (c *Client) Logout(ctx context.Context) error {
	if c.IsConnected() && c.device.IsPaired() {
		_, _ = c.sendIQ(ctx, waBinary.Node{
			Tag: "iq",
			Attrs: waBinary.Attrs{
				"xmlns": "md",
				"type":  "set",
				"to":    types.ServerJID,
			},
			Content: []waBinary.Node{{
				Tag:   "remove-companion-device",
				Attrs: waBinary.Attrs{"jid": c.device.JID, "reason": "user_initiated"},
			}},
		})
	}
	c.Disconnect()
	if err := c.store.ClearDevice(ctx); err != nil {
		return err
	}
	fresh, err := NewFreshDevice()
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.device = fresh
	c.mu.Unlock()
	return nil
}

func (c *Client) connectionLoop(ctx context.Context, done chan struct{}) {
	defer func() {
		c.runMu.Lock()
		if c.runDone == done {
			c.runCancel = nil
			c.runDone = nil
		}
		c.runMu.Unlock()
		close(done)
	}()
	backoff := 1 * time.Second
	const maxBackoff = 60 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		restartImmediate, stopLoop, err := c.runSingleSession(ctx)
		c.connected.Store(false)
		c.closeCurrentConn()

		if stopLoop || ctx.Err() != nil {
			return
		}
		if restartImmediate {
			backoff = 1 * time.Second
			continue
		}
		c.emit(EventDisconnected{Err: err})

		select {
		case <-time.After(backoff):
			if backoff < maxBackoff {
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
		case <-ctx.Done():
			return
		}
	}
}

func (c *Client) runSingleSession(ctx context.Context) (restartImmediate bool, stopLoop bool, sessionErr error) {
	c.logger.Printf("dialing whatsapp websocket (paired=%v)", c.device.IsPaired())
	raw, err := c.dialer(ctx)
	if err != nil {
		c.logger.Printf("dial error: %v", err)
		return false, false, err
	}

	c.mu.RLock()
	noiseKey := c.device.NoiseKey
	payload := c.device.BuildClientPayload(DefaultWAVersion)
	routingInfo := c.device.RoutingInfo
	c.mu.RUnlock()

	nc, err := transport.PerformClientHandshake(ctx, raw, transport.HandshakeConfig{
		NoiseKey:      noiseKey,
		ClientPayload: payload,
		RoutingInfo:   routingInfo,
		RootCertPub:   c.rootCertPub,
		Now:           c.nowFn,
	})
	if err != nil {
		c.logger.Printf("noise handshake error: %v", err)
		_ = raw.Close()
		return false, false, err
	}
	c.logger.Printf("noise handshake succeeded")

	c.mu.Lock()
	c.conn = nc
	c.mu.Unlock()

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	type exitReason struct {
		restart bool
		stop    bool
		err     error
	}
	exitCh := make(chan exitReason, 1)
	signalExit := func(r exitReason) {
		select {
		case exitCh <- r:
		default:
		}
		sessCancel()
	}

	nc.StartReadLoopWithLogger(sessCtx, c.logger, func(node *waBinary.Node) {
		childTag := ""
		if kids := node.Children(); len(kids) > 0 {
			childTag = kids[0].Tag
		}
		c.logger.Printf("recv <%s id=%q type=%q code=%q reason=%q child=%q>", node.Tag, node.AttrString("id"), node.AttrString("type"), node.AttrString("code"), node.AttrString("reason"), childTag)
		switch node.Tag {
		case "success":
			c.connected.Store(true)
			go c.onLoginSuccess(sessCtx)
		case "failure":
			reason := node.AttrString("reason")
			if reason == "401" {
				c.clearStaleDevice(sessCtx)
				c.emit(EventLoggedOut{Reason: "401"})
				signalExit(exitReason{stop: true, err: errors.New("logged out (401)")})
			} else {
				signalExit(exitReason{err: fmt.Errorf("login failure: %s", reason)})
			}
		case "stream:error":
			code := node.AttrString("code")
			if code == "515" {
				// Expected immediately after QR pairing: reconnect immediately with paired credentials.
				c.logger.Printf("stream:error 515 received, reconnecting with paired credentials")
				signalExit(exitReason{restart: true})
				return
			}
			if conflict, replaced := node.ChildByTag("conflict"); replaced {
				if code == "401" || conflict.AttrString("type") == "device_removed" {
					c.clearStaleDevice(sessCtx)
					c.emit(EventLoggedOut{Reason: "device_removed"})
					signalExit(exitReason{stop: true, err: errors.New("device removed (401)")})
					return
				}
				c.emit(EventStreamReplaced{})
				signalExit(exitReason{stop: true, err: errors.New("stream replaced")})
				return
			}
			signalExit(exitReason{err: fmt.Errorf("stream error code=%s", code)})
		case "iq":
			c.handleIncomingIQ(sessCtx, node)
		case "message":
			c.handleIncomingMessageNode(sessCtx, node)
		case "receipt":
			c.handleIncomingReceiptNode(sessCtx, node)
		case "chatstate":
			c.handleChatStateNode(node)
		case "ib":
			c.handleIBNode(sessCtx, node)
		case "notification":
			c.handleNotificationNode(sessCtx, node)
		default:
			c.emit(EventRawNode{Node: node})
		}
	}, func(closeErr error) {
		c.logger.Printf("read loop closed: %v", closeErr)
		signalExit(exitReason{err: closeErr})
	})

	// Keepalive ticker once connected.
	go func() {
		t := time.NewTicker(c.keepaliveInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if !c.connected.Load() {
					continue
				}
				pctx, pcancel := context.WithTimeout(sessCtx, 15*time.Second)
				_, err := c.sendIQ(pctx, waBinary.Node{
					Tag:     "iq",
					Attrs:   waBinary.Attrs{"type": "get", "xmlns": "w:p", "to": types.ServerJID},
					Content: []waBinary.Node{{Tag: "ping"}},
				})
				pcancel()
				if err != nil {
					signalExit(exitReason{err: fmt.Errorf("keepalive failed: %w", err)})
					return
				}
			case <-sessCtx.Done():
				return
			}
		}
	}()

	res := <-exitCh
	return res.restart, res.stop, res.err
}

// SetPassive informs WhatsApp servers whether this companion is active (false) or passive (true).
// Sending <active/> immediately after <success> is required for the primary phone to push initial sync messages.
func (c *Client) SetPassive(ctx context.Context, passive bool) error {
	tag := "active"
	if passive {
		tag = "passive"
	}
	_, err := c.sendIQ(ctx, waBinary.Node{
		Tag: "iq",
		Attrs: waBinary.Attrs{
			"xmlns": "passive",
			"type":  "set",
			"to":    types.ServerJID,
		},
		Content: []waBinary.Node{{Tag: tag}},
	})
	return err
}

func (c *Client) clearStaleDevice(ctx context.Context) {
	c.logger.Printf("clearing invalidated local device credentials after 401")
	_ = c.store.ClearDevice(ctx)
	if fresh, err := NewFreshDevice(); err == nil {
		c.mu.Lock()
		c.device = fresh
		c.mu.Unlock()
	}
}

func (c *Client) onLoginSuccess(ctx context.Context) {
	dbCount, _ := c.store.CountUploadedPreKeys(ctx)
	serverCount, err := c.GetServerPreKeyCount(ctx)
	if err != nil {
		c.logger.Printf("get server prekey count error: %v", err)
	} else {
		c.logger.Printf("prekey counts: db=%d server=%d", dbCount, serverCount)
		if serverCount < MinPreKeyCount || dbCount < MinPreKeyCount {
			batch := c.preKeyBatchSize
			if dbCount == 0 && serverCount == 0 && batch == DefaultPreKeyBatch {
				batch = 812
			}
			if uerr := c.UploadPreKeys(ctx, batch); uerr != nil {
				c.logger.Printf("upload %d prekeys failed: %v", batch, uerr)
			} else {
				c.logger.Printf("uploaded %d prekeys to server", batch)
			}
		}
	}

	if err := c.SetPassive(ctx, false); err != nil {
		c.logger.Printf("post-connect SetPassive(false) failed: %v", err)
	} else {
		c.logger.Printf("post-connect <active/> acknowledged by server")
	}

	c.emit(EventConnected{JID: c.Device().JID})
}

func (c *Client) handleIncomingIQ(ctx context.Context, node *waBinary.Node) {
	children := node.Children()
	if len(children) == 0 {
		return
	}
	switch children[0].Tag {
	case "pair-device":
		c.handlePairDevice(ctx, node)
	case "pair-success":
		c.handlePairSuccess(ctx, node)
	case "ping":
		_ = c.sendNode(ctx, waBinary.Node{
			Tag:   "iq",
			Attrs: waBinary.Attrs{"to": types.ServerJID, "id": node.AttrString("id"), "type": "result"},
		})
	}
}

func (c *Client) sendAck(ctx context.Context, node *waBinary.Node) {
	if node == nil {
		return
	}
	attrs := waBinary.Attrs{
		"class": node.Tag,
		"id":    node.Attrs["id"],
	}
	if from, ok := node.Attrs["from"]; ok {
		attrs["to"] = from
	}
	if participant, ok := node.Attrs["participant"]; ok {
		attrs["participant"] = participant
	}
	if recipient, ok := node.Attrs["recipient"]; ok {
		attrs["recipient"] = recipient
	}
	if node.Tag != "message" {
		if t, ok := node.Attrs["type"]; ok {
			if ts, isStr := t.(string); !isStr || ts != "" {
				attrs["type"] = t
			}
		}
	}
	if err := c.sendNode(ctx, waBinary.Node{Tag: "ack", Attrs: attrs}); err != nil {
		c.logger.Printf("sendAck(%s id=%v) failed: %v", node.Tag, node.Attrs["id"], err)
	}
}

func (c *Client) handleIBNode(ctx context.Context, node *waBinary.Node) {
	if op, ok := node.ChildByTag("offline_preview"); ok {
		c.logger.Printf("offline_preview count=%d msg=%d notif=%d receipt=%d appdata=%d",
			op.AttrInt("count"), op.AttrInt("message"), op.AttrInt("notification"), op.AttrInt("receipt"), op.AttrInt("appdata"))
	}
	if off, ok := node.ChildByTag("offline"); ok {
		c.logger.Printf("offline sync completed count=%d", off.AttrInt("count"))
	}
	if er, ok := node.ChildByTag("edge_routing"); ok {
		if ri, ok := er.ChildByTag("routing_info"); ok {
			if raw := ri.BytesContent(); len(raw) > 0 {
				c.mu.Lock()
				c.device.RoutingInfo = raw
				rec := c.device.ToRecord()
				c.mu.Unlock()
				_ = c.store.SaveDevice(ctx, rec)
			}
		}
	}
}

func (c *Client) handleNotificationNode(ctx context.Context, node *waBinary.Node) {
	// Acknowledge notifications with JID-typed attrs so server pops them from the offline queue.
	c.sendAck(ctx, node)
	if node.AttrString("type") == "encrypt" {
		if cntNode, ok := node.ChildByTag("count"); ok && cntNode.AttrInt("value") < MinPreKeyCount {
			go func() { _ = c.UploadPreKeys(ctx, c.preKeyBatchSize) }()
		}
	}
}

func (c *Client) handleChatStateNode(node *waBinary.Node) {
	chatJID, _ := node.AttrJID("from")
	senderJID, ok := node.AttrJID("participant")
	if !ok {
		senderJID = chatJID
	}
	state := "paused"
	if _, ok := node.ChildByTag("composing"); ok {
		state = "composing"
	}
	c.emit(EventChatPresence{
		ChatJID:   chatJID.ToNonAD(),
		SenderJID: senderJID.ToNonAD(),
		State:     state,
	})
}

func (c *Client) handleIncomingReceiptNode(ctx context.Context, node *waBinary.Node) {
	c.sendAck(ctx, node)
	if node.AttrString("type") == "retry" {
		go c.handleRetryReceipt(ctx, node)
		return
	}
	chatJID, _ := node.AttrJID("from")
	senderJID, ok := node.AttrJID("participant")
	if !ok {
		senderJID = chatJID
	}
	status := "delivered"
	switch node.AttrString("type") {
	case "read", "read-self":
		status = "read"
	case "played", "played-self":
		status = "played"
	}
	ids := []string{node.AttrString("id")}
	if listNode, ok := node.ChildByTag("list"); ok {
		for _, item := range listNode.ChildrenByTag("item") {
			if id := item.AttrString("id"); id != "" {
				ids = append(ids, id)
			}
		}
	}
	c.emit(EventReceipt{
		ChatJID:    chatJID.ToNonAD(),
		SenderJID:  senderJID.ToNonAD(),
		MessageIDs: ids,
		Status:     status,
		Timestamp:  node.AttrInt("t"),
	})
}

func (c *Client) handleIncomingMessageNode(ctx context.Context, node *waBinary.Node) {
	if c.onMessageNode != nil {
		c.onMessageNode(ctx, node)
		return
	}
	c.decryptAndDispatchMessage(ctx, node)
}

func (c *Client) sendNode(ctx context.Context, n waBinary.Node) error {
	if c.sendNodeHook != nil {
		return c.sendNodeHook(ctx, n)
	}
	c.mu.RLock()
	conn := c.conn
	c.mu.RUnlock()
	if conn == nil {
		return transport.ErrConnClosed
	}
	return conn.SendNode(ctx, n)
}

func (c *Client) sendIQ(ctx context.Context, n waBinary.Node) (*waBinary.Node, error) {
	if c.sendIQHook != nil {
		return c.sendIQHook(ctx, n)
	}
	c.mu.RLock()
	conn := c.conn
	c.mu.RUnlock()
	if conn == nil {
		return nil, transport.ErrConnClosed
	}
	return conn.SendIQ(ctx, n)
}

func (c *Client) closeCurrentConn() {
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}
