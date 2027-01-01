package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"budgie/internal/config"
	"budgie/internal/ipc"
	"budgie/internal/sendqueue"
	"budgie/internal/store"
	waClient "budgie/internal/wa/client"
	"budgie/internal/wa/wire"
)

// Options configures a Budgie Daemon instance.
type Options struct {
	Config   config.Config
	Backend  Backend // optional: defaults to production WhatsAppBackend
	Logger   *log.Logger
	OnNotify func(chat store.Chat, msg store.Message) // optional desktop notification hook
}

// Daemon owns the persistent WhatsApp session, SQLite writer, rate-limited send queue,
// event pub/sub hub, and NDJSON Unix domain socket server.
type Daemon struct {
	cfg       config.Config
	store     *store.Store
	backend   Backend
	queue     *sendqueue.Queue
	ipcSrv    *ipc.Server
	logger    *log.Logger
	onNotify  func(store.Chat, store.Message)
	startedAt time.Time

	runCtx context.Context
	cancel context.CancelFunc

	loginMu        sync.Mutex
	qrFirstTimeout time.Duration
	qrNextTimeout  time.Duration

	subMu sync.RWMutex
	subs  map[uint64]chan ipc.Event
	subID uint64
}

// New initializes the Daemon, opening SQLite WAL and wiring up the backend & IPC server.
func New(ctx context.Context, opts Options) (*Daemon, error) {
	if err := opts.Config.EnsureDirs(); err != nil {
		return nil, err
	}
	st, err := store.Open(ctx, opts.Config.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}

	logger := opts.Logger
	if logger == nil {
		logger = log.New(os.Stderr, "[budgied] ", log.LstdFlags)
	}

	be := opts.Backend
	if be == nil {
		be, err = NewWhatsAppBackend(ctx, st, logger)
		if err != nil {
			_ = st.Close()
			return nil, fmt.Errorf("init whatsapp backend: %w", err)
		}
	}

	d := &Daemon{
		cfg:            opts.Config,
		store:          st,
		backend:        be,
		queue:          sendqueue.New(opts.Config.SendMinJitter, opts.Config.SendMaxJitter, 64),
		logger:         logger,
		onNotify:       opts.OnNotify,
		startedAt:      time.Now(),
		qrFirstTimeout: 60 * time.Second,
		qrNextTimeout:  20 * time.Second,
		subs:           make(map[uint64]chan ipc.Event),
	}
	d.ipcSrv = ipc.NewServer(opts.Config.SocketPath, d.handleRPC)
	be.OnEvent(d.handleBackendEvent)
	return d, nil
}

// Start binds the Unix socket, writes PID, connects WhatsApp (if paired), and serves until ctx cancels.
func (d *Daemon) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	d.runCtx = runCtx
	d.cancel = cancel
	defer cancel()

	if err := d.ipcSrv.Listen(); err != nil {
		return err
	}
	_ = os.WriteFile(d.cfg.PIDPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer os.Remove(d.cfg.PIDPath)

	if d.backend.IsPaired() {
		if err := d.backend.Connect(runCtx); err != nil {
			d.logger.Printf("initial whatsapp connect error: %v", err)
		}
	}

	// Periodic media cache TTL cleanup.
	go d.mediaCachePruneLoop(runCtx)

	err := d.ipcSrv.Serve(runCtx)
	d.Shutdown()
	return err
}

// Shutdown cleanly closes the IPC server, WhatsApp connection, send queue, and SQLite pools.
func (d *Daemon) Shutdown() {
	if d.cancel != nil {
		d.cancel()
	}
	_ = d.ipcSrv.Close()
	d.backend.Disconnect()
	d.queue.Close()
	_ = d.store.Close()
}

// Store returns the underlying SQLite store (helpful for tests).
func (d *Daemon) Store() *store.Store { return d.store }

func (d *Daemon) subscribe() (uint64, chan ipc.Event) {
	ch := make(chan ipc.Event, 64)
	d.subMu.Lock()
	d.subID++
	id := d.subID
	d.subs[id] = ch
	d.subMu.Unlock()
	return id, ch
}

func (d *Daemon) unsubscribe(id uint64) {
	d.subMu.Lock()
	if ch, ok := d.subs[id]; ok {
		delete(d.subs, id)
		close(ch)
	}
	d.subMu.Unlock()
}

func (d *Daemon) publish(evt ipc.Event) {
	d.subMu.RLock()
	for _, ch := range d.subs {
		select {
		case ch <- evt:
		default:
			// Drop for slow subscribers rather than stalling daemon ingestion.
		}
	}
	d.subMu.RUnlock()
}

func (d *Daemon) handleBackendEvent(raw any) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	switch e := raw.(type) {
	case waClient.EventQR:
		if len(e.Codes) > 0 {
			d.publish(ipc.Event{Type: "qr_batch", QRCodes: append([]string(nil), e.Codes...), Timestamp: time.Now().Unix()})
		}
	case waClient.EventPairSuccess:
		d.publish(ipc.Event{Type: "pair_success", JID: e.JID.String(), Timestamp: time.Now().Unix()})
	case waClient.EventPairError:
		d.publish(ipc.Event{Type: "pair_error", Error: e.Err.Error(), Timestamp: time.Now().Unix()})
	case waClient.EventConnected:
		d.publish(ipc.Event{Type: "connected", JID: e.JID.String(), Timestamp: time.Now().Unix()})
	case waClient.EventDisconnected:
		msg := ""
		if e.Err != nil {
			msg = e.Err.Error()
		}
		d.publish(ipc.Event{Type: "disconnected", Error: msg, Timestamp: time.Now().Unix()})
	case waClient.EventChatPresence:
		d.publish(ipc.Event{
			Type:      "typing",
			ChatJID:   e.ChatJID.String(),
			SenderJID: e.SenderJID.String(),
			State:     e.State,
			Timestamp: time.Now().Unix(),
		})
	case waClient.EventReceipt:
		chatJID := d.canonicalJID(e.ChatJID.String())
		for _, id := range e.MessageIDs {
			_ = d.store.UpdateMessageStatus(ctx, chatJID, id, e.Status)
			d.publish(ipc.Event{
				Type:      "receipt",
				ChatJID:   chatJID,
				MessageID: id,
				Status:    e.Status,
				Timestamp: e.Timestamp,
			})
		}
	case waClient.EventMessage:
		d.ingestIncomingMessage(ctx, e)
	case waClient.EventHistorySync:
		if e.Notification != nil {
			notif := e.Notification
			go func() {
				hctx, hcancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer hcancel()
				hs, err := d.backend.DownloadHistorySync(hctx, notif)
				if err != nil {
					d.logger.Printf("history sync download/decode failed: %v", err)
					return
				}
				cc, mc, err := waClient.IngestHistorySync(hctx, d.store, hs)
				if err != nil {
					d.logger.Printf("history sync ingest failed: %v", err)
					return
				}
				d.logger.Printf("history sync ingested type=%d chunk=%d chats=%d msgs=%d", hs.SyncType, hs.ChunkOrder, cc, mc)
				d.publish(ipc.Event{Type: "chat_update", Timestamp: time.Now().Unix()})
			}()
		}
	}
}

func (d *Daemon) canonicalJID(jid string) string {
	if pn, ok := d.store.ResolvePNFromLID(jid); ok {
		return pn
	}
	return jid
}

func (d *Daemon) ingestIncomingMessage(ctx context.Context, e waClient.EventMessage) {
	chatJID := d.canonicalJID(e.ChatJID.String())
	senderJID := d.canonicalJID(e.SenderJID.String())

	if e.PushName != "" && !e.IsFromMe {
		_ = d.store.UpsertContact(ctx, store.Contact{JID: senderJID, PushName: e.PushName})
	}
	if e.Message == nil {
		return
	}
	unwrapped := e.Message.Unwrap()
	if unwrapped == nil {
		return
	}

	// Reaction message updates reactions table instead of inserting a separate message row.
	if unwrapped.ReactionMessage != nil {
		rm := unwrapped.ReactionMessage
		targetChat := chatJID
		if rm.Key.RemoteJID != "" {
			targetChat = d.canonicalJID(rm.Key.RemoteJID)
		}
		_ = d.store.UpsertReaction(ctx, store.Reaction{
			ChatJID:   targetChat,
			MessageID: rm.Key.ID,
			SenderJID: senderJID,
			Emoji:     rm.Text,
			Timestamp: e.Timestamp,
		})
		d.publish(ipc.Event{
			Type:      "chat_update",
			ChatJID:   targetChat,
			MessageID: rm.Key.ID,
			Timestamp: e.Timestamp,
		})
		return
	}

	// Revoke/edit protocol messages.
	if unwrapped.ProtocolMessage != nil {
		pm := unwrapped.ProtocolMessage
		if pm.Type == wire.ProtocolTypeRevoke && pm.Key != nil {
			_ = d.store.DeleteMessage(ctx, chatJID, pm.Key.ID)
			d.publish(ipc.Event{Type: "chat_update", ChatJID: chatJID, MessageID: pm.Key.ID, Timestamp: e.Timestamp})
			return
		}
		if pm.Type == wire.ProtocolTypeMessageEdit && pm.Key != nil && pm.EditedMessage != nil {
			editedText := pm.EditedMessage.ExtractText()
			if editedText != "" {
				_ = d.store.UpsertMessage(ctx, store.Message{
					ID:        pm.Key.ID,
					ChatJID:   chatJID,
					SenderJID: senderJID,
					Timestamp: e.Timestamp,
					TextBody:  editedText,
					IsFromMe:  e.IsFromMe,
				}, false)
				d.publish(ipc.Event{Type: "chat_update", ChatJID: chatJID, MessageID: pm.Key.ID, Timestamp: e.Timestamp})
			}
			return
		}
		return
	}

	msg := waClient.ConvertWireMessage(chatJID, senderJID, e.ID, e.Timestamp, e.IsFromMe, unwrapped)
	if msg.TextBody == "" && msg.MediaType == "" {
		return
	}
	if err := d.store.UpsertMessage(ctx, msg, !e.IsFromMe); err != nil {
		d.logger.Printf("ingest message error: %v", err)
		return
	}

	chat, _ := d.store.GetChat(ctx, chatJID)
	pubMsg := msg
	if pubMsg.IsFromMe {
		pubMsg.SenderName = "You"
	} else {
		pubMsg.SenderName = d.store.ResolveDisplayName(pubMsg.SenderJID)
	}
	if pubMsg.ReplyToSender != "" {
		pubMsg.ReplyToSenderName = d.store.ResolveDisplayName(pubMsg.ReplyToSender)
	}
	pubMsg.TextBody = d.store.ResolveMentions(pubMsg.TextBody)
	pubMsg.ReplyToPreview = d.store.ResolveMentions(pubMsg.ReplyToPreview)

	d.publish(ipc.Event{
		Type:      "message",
		ChatJID:   chatJID,
		ChatName:  chat.Name,
		SenderJID: senderJID,
		MessageID: pubMsg.ID,
		Timestamp: pubMsg.Timestamp,
		Message:   &pubMsg,
	})

	if !e.IsFromMe && d.onNotify != nil && d.cfg.NotificationsEnabled && !chat.IsMuted {
		go d.onNotify(chat, msg)
	}
}

func (d *Daemon) handleRPC(ctx context.Context, req ipc.Request, sendStream func(any) error) (any, error) {
	switch req.Method {
	case ipc.MethodDaemonStatus:
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		jid, _, _ := d.backend.DeviceInfo()
		return ipc.DaemonStatusResult{
			Running:    true,
			PID:        os.Getpid(),
			SocketPath: d.cfg.SocketPath,
			DBPath:     d.cfg.DBPath,
			UptimeSec:  int64(time.Since(d.startedAt).Seconds()),
			Connected:  d.backend.IsConnected(),
			Paired:     d.backend.IsPaired(),
			DeviceJID:  jid,
			QueueDepth: d.queue.Depth(),
			RSSBytes:   ms.Sys,
		}, nil

	case ipc.MethodDaemonShutdown:
		go func() {
			time.Sleep(20 * time.Millisecond)
			if d.cancel != nil {
				d.cancel()
			}
		}()
		return map[string]bool{"ok": true}, nil

	case ipc.MethodAuthStatus:
		jid, lid, plat := d.backend.DeviceInfo()
		return ipc.AuthStatusResult{
			Paired:    d.backend.IsPaired(),
			Connected: d.backend.IsConnected(),
			JID:       jid,
			LID:       lid,
			Platform:  plat,
		}, nil

	case ipc.MethodAuthLogout:
		if err := d.backend.Logout(ctx); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case ipc.MethodAuthLogin:
		return nil, d.handleAuthLogin(ctx, sendStream)

	case ipc.MethodChatsList:
		var p ipc.ChatsListParams
		_ = json.Unmarshal(req.Params, &p)
		return d.store.ListChats(ctx, p.UnreadOnly, p.Limit)

	case ipc.MethodChatsResolve:
		var p ipc.ChatsResolveParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		return d.store.ResolveChat(ctx, p.Query)

	case ipc.MethodChatsSetDraft:
		var p ipc.ChatsSetDraftParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		if err := d.store.SetChatDraft(ctx, p.ChatJID, p.Draft); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case ipc.MethodChatsParticipants:
		var p ipc.ChatsParticipantsParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		parts, err := d.store.ListGroupParticipants(ctx, p.ChatJID)
		if err == nil && len(parts) == 0 && strings.HasSuffix(p.ChatJID, "@g.us") && d.backend.IsConnected() {
			gctx, gcancel := context.WithTimeout(ctx, 5*time.Second)
			_ = d.backend.FetchGroupParticipants(gctx, p.ChatJID)
			gcancel()
			parts, err = d.store.ListGroupParticipants(ctx, p.ChatJID)
		}
		return parts, err

	case ipc.MethodMessagesList:
		var p ipc.MessagesListParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		chat, err := d.store.ResolveChat(ctx, p.ChatQuery)
		if err != nil {
			return nil, err
		}
		msgs, err := d.store.ListMessages(ctx, chat.JID, p.Limit, p.SinceTS)
		if err != nil {
			return nil, err
		}
		return ipc.MessagesListResult{Chat: chat, Messages: msgs}, nil

	case ipc.MethodSearch:
		var p ipc.SearchParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		chatJID := ""
		if p.ChatQuery != "" {
			chat, err := d.store.ResolveChat(ctx, p.ChatQuery)
			if err != nil {
				return nil, err
			}
			chatJID = chat.JID
		}
		return d.store.SearchMessages(ctx, p.Query, chatJID, p.Limit)

	case ipc.MethodSend:
		var p ipc.SendParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		chat, err := d.store.ResolveChat(ctx, p.ChatQuery)
		if err != nil {
			return nil, err
		}
		var res ipc.SendResult
		err = d.queue.Submit(ctx, func(qctx context.Context) error {
			now := time.Now().Unix()
			if p.FilePath != "" {
				id, msg, err := d.backend.SendFile(qctx, chat.JID, p.FilePath, p.Caption)
				if err != nil {
					return err
				}
				_ = d.store.UpsertMessage(qctx, msg, false)
				_ = d.store.SetChatDraft(qctx, chat.JID, "")
				d.publish(ipc.Event{Type: "message", ChatJID: chat.JID, ChatName: chat.Name, MessageID: id, Timestamp: msg.Timestamp, Message: &msg})
				res = ipc.SendResult{MessageID: id, ChatJID: chat.JID, ChatName: chat.Name, Timestamp: msg.Timestamp}
				return nil
			}
			id, err := d.backend.SendText(qctx, chat.JID, p.Text)
			if err != nil {
				return err
			}
			myJID, _, _ := d.backend.DeviceInfo()
			msg := store.Message{
				ID:        id,
				ChatJID:   chat.JID,
				SenderJID: myJID,
				Timestamp: now,
				TextBody:  p.Text,
				IsFromMe:  true,
				Status:    "sent",
			}
			_ = d.store.UpsertMessage(qctx, msg, false)
			_ = d.store.SetChatDraft(qctx, chat.JID, "")
			d.publish(ipc.Event{Type: "message", ChatJID: chat.JID, ChatName: chat.Name, MessageID: id, Timestamp: now, Message: &msg})
			res = ipc.SendResult{MessageID: id, ChatJID: chat.JID, ChatName: chat.Name, Timestamp: now}
			return nil
		})
		return res, err

	case ipc.MethodReply:
		var p ipc.ReplyParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		orig, err := d.store.GetMessageByID(ctx, p.MessageID)
		if err != nil {
			return nil, fmt.Errorf("lookup message %s: %w", p.MessageID, err)
		}
		chat, _ := d.store.GetChat(ctx, orig.ChatJID)
		var res ipc.SendResult
		err = d.queue.Submit(ctx, func(qctx context.Context) error {
			id, err := d.backend.SendReply(qctx, orig.ChatJID, orig.ID, orig.SenderJID, orig.TextBody, p.Text)
			if err != nil {
				return err
			}
			now := time.Now().Unix()
			myJID, _, _ := d.backend.DeviceInfo()
			msg := store.Message{
				ID:             id,
				ChatJID:        orig.ChatJID,
				SenderJID:      myJID,
				Timestamp:      now,
				TextBody:       p.Text,
				ReplyToID:      orig.ID,
				ReplyToSender:  orig.SenderJID,
				ReplyToPreview: orig.TextBody,
				IsFromMe:       true,
				Status:         "sent",
			}
			_ = d.store.UpsertMessage(qctx, msg, false)
			d.publish(ipc.Event{Type: "message", ChatJID: orig.ChatJID, ChatName: chat.Name, MessageID: id, Timestamp: now, Message: &msg})
			res = ipc.SendResult{MessageID: id, ChatJID: orig.ChatJID, ChatName: chat.Name, Timestamp: now}
			return nil
		})
		return res, err

	case ipc.MethodReact:
		var p ipc.ReactParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		orig, err := d.store.GetMessageByID(ctx, p.MessageID)
		if err != nil {
			return nil, fmt.Errorf("lookup message %s: %w", p.MessageID, err)
		}
		var res ipc.SendResult
		err = d.queue.Submit(ctx, func(qctx context.Context) error {
			id, err := d.backend.SendReaction(qctx, orig.ChatJID, orig.ID, orig.IsFromMe, p.Emoji)
			if err != nil {
				return err
			}
			now := time.Now().Unix()
			myJID, _, _ := d.backend.DeviceInfo()
			_ = d.store.UpsertReaction(qctx, store.Reaction{
				ChatJID:   orig.ChatJID,
				MessageID: orig.ID,
				SenderJID: myJID,
				Emoji:     p.Emoji,
				Timestamp: now,
			})
			d.publish(ipc.Event{Type: "chat_update", ChatJID: orig.ChatJID, MessageID: orig.ID, Timestamp: now})
			res = ipc.SendResult{MessageID: id, ChatJID: orig.ChatJID, Timestamp: now}
			return nil
		})
		return res, err

	case ipc.MethodRead:
		var p ipc.ReadParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		chat, err := d.store.ResolveChat(ctx, p.ChatQuery)
		if err != nil {
			return nil, err
		}
		msgs, _ := d.store.ListMessages(ctx, chat.JID, 20, 0)
		var unreadIDs []string
		var lastSender string
		for _, m := range msgs {
			if !m.IsFromMe {
				unreadIDs = append(unreadIDs, m.ID)
				lastSender = m.SenderJID
			}
		}
		if len(unreadIDs) > 0 {
			_ = d.backend.MarkRead(ctx, chat.JID, lastSender, unreadIDs)
		}
		if err := d.store.SetChatUnread(ctx, chat.JID, 0); err != nil {
			return nil, err
		}
		d.publish(ipc.Event{Type: "chat_update", ChatJID: chat.JID, Timestamp: time.Now().Unix()})
		return map[string]any{"ok": true, "chat_jid": chat.JID, "marked": len(unreadIDs)}, nil

	case ipc.MethodMediaDownload:
		var p ipc.MediaDownloadParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, err
		}
		msg, err := d.store.GetMessageByID(ctx, p.MessageID)
		if err != nil {
			return nil, err
		}
		localPath, err := d.backend.DownloadMedia(ctx, msg, d.cfg.MediaDir)
		if err != nil {
			return nil, err
		}
		_ = d.store.UpdateMessageMediaPath(ctx, msg.ChatJID, msg.ID, localPath)
		return ipc.MediaDownloadResult{MessageID: msg.ID, Path: localPath, Mime: msg.MediaMime}, nil

	case ipc.MethodEventsSubscribe:
		var p ipc.SubscribeParams
		_ = json.Unmarshal(req.Params, &p)
		filterJID := ""
		if p.ChatQuery != "" {
			chat, err := d.store.ResolveChat(ctx, p.ChatQuery)
			if err != nil {
				return nil, err
			}
			filterJID = chat.JID
		}
		subID, ch := d.subscribe()
		defer d.unsubscribe(subID)
		for {
			select {
			case evt, ok := <-ch:
				if !ok {
					return nil, nil
				}
				if filterJID != "" && evt.ChatJID != filterJID {
					continue
				}
				if err := sendStream(evt); err != nil {
					return nil, err
				}
			case <-ctx.Done():
				return nil, nil
			}
		}

	default:
		return nil, errors.New("unknown rpc method: " + req.Method)
	}
}

func (d *Daemon) handleAuthLogin(ctx context.Context, sendStream func(any) error) error {
	if d.backend.IsPaired() && d.backend.IsConnected() {
		jid, _, _ := d.backend.DeviceInfo()
		return sendStream(ipc.Event{Type: "connected", JID: jid, Timestamp: time.Now().Unix()})
	}

	d.loginMu.Lock()
	defer d.loginMu.Unlock()

	if d.backend.IsPaired() && d.backend.IsConnected() {
		jid, _, _ := d.backend.DeviceInfo()
		return sendStream(ipc.Event{Type: "connected", JID: jid, Timestamp: time.Now().Unix()})
	}

	connectCtx := d.runCtx
	if connectCtx == nil {
		connectCtx = context.Background()
	}

	// For unpaired login, always reset any stale unpaired session so WhatsApp sends fresh QR refs.
	if !d.backend.IsPaired() {
		d.backend.Disconnect()
	}

	subID, ch := d.subscribe()
	defer d.unsubscribe(subID)

	if err := d.backend.Connect(connectCtx); err != nil {
		return err
	}

	// Tear down an unpaired session if the caller aborts or QR codes time out.
	paired := d.backend.IsPaired()
	defer func() {
		if !paired && !d.backend.IsPaired() {
			d.backend.Disconnect()
		}
	}()

	var pendingQRs []string
	var qrTimer *time.Timer
	var qrTimerCh <-chan time.Time
	stopQRTimer := func() {
		if qrTimer != nil {
			if !qrTimer.Stop() {
				select {
				case <-qrTimer.C:
				default:
				}
			}
			qrTimer = nil
			qrTimerCh = nil
		}
	}
	defer stopQRTimer()

	emitNextQR := func() error {
		if len(pendingQRs) == 0 {
			stopQRTimer()
			return errors.New("QR login timed out; run 'budgie auth login' again")
		}
		timeout := d.qrNextTimeout
		if len(pendingQRs) >= 6 {
			timeout = d.qrFirstTimeout
		}
		code := pendingQRs[0]
		pendingQRs = pendingQRs[1:]

		if err := sendStream(ipc.Event{
			Type:      "qr",
			QRCode:    code,
			Timeout:   int(timeout.Seconds()),
			Timestamp: time.Now().Unix(),
		}); err != nil {
			return err
		}
		stopQRTimer()
		qrTimer = time.NewTimer(timeout)
		qrTimerCh = qrTimer.C
		return nil
	}

	for {
		select {
		case <-qrTimerCh:
			if err := emitNextQR(); err != nil {
				return err
			}
		case evt, ok := <-ch:
			if !ok {
				return nil
			}
			switch evt.Type {
			case "qr_batch":
				if paired || len(evt.QRCodes) == 0 {
					continue
				}
				pendingQRs = append([]string(nil), evt.QRCodes...)
				if err := emitNextQR(); err != nil {
					return err
				}
			case "pair_success":
				paired = true
				pendingQRs = nil
				stopQRTimer()
				if err := sendStream(evt); err != nil {
					return err
				}
			case "connected":
				paired = true
				pendingQRs = nil
				stopQRTimer()
				return sendStream(evt)
			case "pair_error":
				pendingQRs = nil
				stopQRTimer()
				_ = sendStream(evt)
				return errors.New(evt.Error)
			case "disconnected":
				if evt.Error != "" {
					d.logger.Printf("auth.login session disconnected: %s", evt.Error)
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *Daemon) mediaCachePruneLoop(ctx context.Context) {
	t := time.NewTicker(1 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			_, _ = PruneMediaCache(d.cfg.MediaDir, d.cfg.MediaRetentionTTL, d.cfg.MediaMaxCacheBytes, time.Now())
		case <-ctx.Done():
			return
		}
	}
}

// PruneMediaCache removes cached media files older than ttl or exceeding maxBytes (oldest first).
func PruneMediaCache(dir string, ttl time.Duration, maxBytes int64, now time.Time) (int, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	type fileInfo struct {
		path    string
		size    int64
		modTime time.Time
	}
	var kept []fileInfo
	var totalBytes int64
	removed := 0

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if ttl > 0 && now.Sub(info.ModTime()) > ttl {
			if os.Remove(p) == nil {
				removed++
			}
			continue
		}
		totalBytes += info.Size()
		kept = append(kept, fileInfo{path: p, size: info.Size(), modTime: info.ModTime()})
	}

	// Evict oldest files if still over maxBytes.
	if maxBytes > 0 && totalBytes > maxBytes {
		// Simple selection of oldest files.
		for i := 0; i < len(kept); i++ {
			for j := i + 1; j < len(kept); j++ {
				if kept[j].modTime.Before(kept[i].modTime) {
					kept[i], kept[j] = kept[j], kept[i]
				}
			}
		}
		for _, f := range kept {
			if totalBytes <= maxBytes {
				break
			}
			if os.Remove(f.path) == nil {
				totalBytes -= f.size
				removed++
			}
		}
	}
	return removed, nil
}
