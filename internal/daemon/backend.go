package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"budgie/internal/store"
	waClient "budgie/internal/wa/client"
	waMedia "budgie/internal/wa/media"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
)

// Backend abstracts the WhatsApp protocol client for production and deterministic testing.
type Backend interface {
	Connect(ctx context.Context) error
	Disconnect()
	Logout(ctx context.Context) error
	IsConnected() bool
	IsPaired() bool
	DeviceInfo() (jid, lid, platform string)
	OnEvent(fn func(any))

	SendText(ctx context.Context, chatJID string, text string) (string, error)
	SendFile(ctx context.Context, chatJID, localPath, caption string) (string, store.Message, error)
	SendReply(ctx context.Context, chatJID, replyToID, replyToSender, replyQuote, text string) (string, error)
	SendReaction(ctx context.Context, chatJID, targetMsgID string, targetFromMe bool, emoji string) (string, error)
	MarkRead(ctx context.Context, chatJID, senderJID string, msgIDs []string) error
	DownloadMedia(ctx context.Context, msg store.Message, destDir string) (string, error)
	DownloadHistorySync(ctx context.Context, notif *wire.HistorySyncNotification) (wire.HistorySync, error)
	FetchGroupParticipants(ctx context.Context, groupJID string) error
}

// WhatsAppBackend wraps our from-scratch wa/client.Client.
type WhatsAppBackend struct {
	cli *waClient.Client
}

func NewWhatsAppBackend(ctx context.Context, st *store.Store, logger *log.Logger) (*WhatsAppBackend, error) {
	cli, err := waClient.New(ctx, waClient.Options{Store: st, Logger: logger})
	if err != nil {
		return nil, err
	}
	return &WhatsAppBackend{cli: cli}, nil
}

func (b *WhatsAppBackend) Connect(ctx context.Context) error { return b.cli.Connect(ctx) }
func (b *WhatsAppBackend) Disconnect()                       { b.cli.Disconnect() }
func (b *WhatsAppBackend) Logout(ctx context.Context) error  { return b.cli.Logout(ctx) }
func (b *WhatsAppBackend) IsConnected() bool                 { return b.cli.IsConnected() }
func (b *WhatsAppBackend) IsPaired() bool                    { return b.cli.Device().IsPaired() }
func (b *WhatsAppBackend) OnEvent(fn func(any))              { b.cli.AddEventHandler(fn) }

func (b *WhatsAppBackend) DeviceInfo() (string, string, string) {
	d := b.cli.Device()
	return d.JID.String(), d.LID.String(), d.Platform
}

func (b *WhatsAppBackend) SendText(ctx context.Context, chatJID, text string) (string, error) {
	j, err := types.ParseJID(chatJID)
	if err != nil {
		return "", err
	}
	return b.cli.SendText(ctx, j, text)
}

func (b *WhatsAppBackend) FetchGroupParticipants(ctx context.Context, groupJID string) error {
	j, err := types.ParseJID(groupJID)
	if err != nil || !j.IsGroup() {
		return err
	}
	_, _, err = b.cli.FetchGroupParticipants(ctx, j)
	return err
}

func (b *WhatsAppBackend) SendFile(ctx context.Context, chatJID, localPath, caption string) (string, store.Message, error) {
	j, err := types.ParseJID(chatJID)
	if err != nil {
		return "", store.Message{}, err
	}
	info, err := os.Stat(localPath)
	if err != nil {
		return "", store.Message{}, err
	}
	mtype, kind, mimeType := detectMediaKind(localPath)
	up, err := b.cli.UploadMediaFile(ctx, localPath, mtype)
	if err != nil {
		return "", store.Message{}, err
	}

	att := &wire.MediaAttachment{
		URL:           up.URL,
		DirectPath:    up.DirectPath,
		Mimetype:      mimeType,
		Caption:       caption,
		FileName:      filepath.Base(localPath),
		MediaKey:      up.MediaKey,
		FileSHA256:    up.FileSHA256,
		FileEncSHA256: up.FileEncSHA256,
		FileLength:    up.FileLength,
	}
	wm := &wire.Message{}
	switch kind {
	case "image":
		wm.ImageMessage = att
	case "video":
		wm.VideoMessage = att
	case "audio":
		wm.AudioMessage = att
	default:
		wm.DocumentMessage = att
	}

	msgID, err := b.cli.SendMessage(ctx, j, wm, "")
	if err != nil {
		return "", store.Message{}, err
	}
	return msgID, store.Message{
		ID:              msgID,
		ChatJID:         chatJID,
		SenderJID:       b.cli.Device().JID.ToNonAD().String(),
		Timestamp:       time.Now().Unix(),
		TextBody:        caption,
		MediaType:       kind,
		MediaPath:       localPath,
		MediaMime:       mimeType,
		MediaSize:       info.Size(),
		MediaDirectPath: up.DirectPath,
		MediaKey:        up.MediaKey,
		MediaSHA256:     up.FileSHA256,
		MediaEncSHA256:  up.FileEncSHA256,
		IsFromMe:        true,
		Status:          "sent",
	}, nil
}

func (b *WhatsAppBackend) SendReply(ctx context.Context, chatJID, replyToID, replyToSender, replyQuote, text string) (string, error) {
	j, err := types.ParseJID(chatJID)
	if err != nil {
		return "", err
	}
	return b.cli.SendReply(ctx, j, replyToID, replyToSender, replyQuote, text)
}

func (b *WhatsAppBackend) SendReaction(ctx context.Context, chatJID, targetMsgID string, targetFromMe bool, emoji string) (string, error) {
	j, err := types.ParseJID(chatJID)
	if err != nil {
		return "", err
	}
	return b.cli.SendReaction(ctx, j, targetMsgID, targetFromMe, emoji)
}

func (b *WhatsAppBackend) MarkRead(ctx context.Context, chatJID, senderJID string, msgIDs []string) error {
	cj, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	sj, _ := types.ParseJID(senderJID)
	return b.cli.MarkRead(ctx, cj, sj, msgIDs)
}

func (b *WhatsAppBackend) DownloadMedia(ctx context.Context, msg store.Message, destDir string) (string, error) {
	if msg.MediaPath != "" {
		if _, err := os.Stat(msg.MediaPath); err == nil {
			return msg.MediaPath, nil
		}
	}
	if msg.MediaDirectPath == "" || len(msg.MediaKey) == 0 {
		return "", fmt.Errorf("message %s has no downloadable media metadata", msg.ID)
	}
	mtype := mediaTypeFromKind(msg.MediaType)
	ext := extFromMime(msg.MediaMime, msg.MediaType)
	nameHash := sha256.Sum256([]byte(msg.ChatJID + "|" + msg.ID))
	destPath := filepath.Join(destDir, hex.EncodeToString(nameHash[:16])+ext)
	if err := b.cli.DownloadMediaToFile(ctx, msg.MediaDirectPath, msg.MediaKey, msg.MediaSHA256, msg.MediaEncSHA256, mtype, destPath); err != nil {
		return "", err
	}
	return destPath, nil
}

func (b *WhatsAppBackend) DownloadHistorySync(ctx context.Context, notif *wire.HistorySyncNotification) (wire.HistorySync, error) {
	if notif == nil {
		return wire.HistorySync{}, fmt.Errorf("nil history sync notification")
	}
	if len(notif.InitialHistBootstrapInlineBytes) > 0 {
		return waClient.DecodeHistorySyncBlob(notif.InitialHistBootstrapInlineBytes)
	}
	tmp, err := os.CreateTemp("", "budgie-histsync-*")
	if err != nil {
		return wire.HistorySync{}, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	if err := b.cli.DownloadMediaToFile(ctx, notif.DirectPath, notif.MediaKey, notif.FileSHA256, notif.FileEncSHA256, waMedia.MediaHistory, tmpPath); err != nil {
		return wire.HistorySync{}, err
	}
	compressed, err := os.ReadFile(tmpPath)
	if err != nil {
		return wire.HistorySync{}, err
	}
	return waClient.DecodeHistorySyncBlob(compressed)
}

func detectMediaKind(path string) (waMedia.MediaType, string, string) {
	ext := strings.ToLower(filepath.Ext(path))
	mimeType := mime.TypeByExtension(ext)
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return waMedia.MediaImage, "image", mimeType
	case strings.HasPrefix(mimeType, "video/"):
		return waMedia.MediaVideo, "video", mimeType
	case strings.HasPrefix(mimeType, "audio/") || ext == ".ogg" || ext == ".opus":
		if mimeType == "" {
			mimeType = "audio/ogg; codecs=opus"
		}
		return waMedia.MediaAudio, "audio", mimeType
	default:
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		return waMedia.MediaDocument, "document", mimeType
	}
}

func mediaTypeFromKind(kind string) waMedia.MediaType {
	switch kind {
	case "image":
		return waMedia.MediaImage
	case "video":
		return waMedia.MediaVideo
	case "audio":
		return waMedia.MediaAudio
	default:
		return waMedia.MediaDocument
	}
}

func extFromMime(mimeType, kind string) string {
	if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
		return exts[0]
	}
	switch kind {
	case "image":
		return ".jpg"
	case "video":
		return ".mp4"
	case "audio":
		return ".ogg"
	default:
		return ".bin"
	}
}

// --- FakeBackend for deterministic offline tests ---

type FakeBackend struct {
	mu        sync.Mutex
	Paired    bool
	Connected bool
	JID       string
	LID       string
	Platform  string
	handlers  []func(any)
	SentTexts []struct{ Chat, Text string }
	SentFiles []struct{ Chat, Path, Caption string }
	ReadChats []string
}

func NewFakeBackend(jid string) *FakeBackend {
	return &FakeBackend{Paired: jid != "", Connected: jid != "", JID: jid, Platform: "test"}
}

func (f *FakeBackend) Connect(context.Context) error {
	f.mu.Lock()
	f.Connected = f.Paired
	paired := f.Paired
	jidStr := f.JID
	f.mu.Unlock()
	if !paired {
		go f.Emit(waClient.EventQR{Codes: []string{
			"FAKE-QR-1,NOISE,IDENT,ADV",
			"FAKE-QR-2,NOISE,IDENT,ADV",
			"FAKE-QR-3,NOISE,IDENT,ADV",
		}})
	} else {
		j, _ := types.ParseJID(jidStr)
		go f.Emit(waClient.EventConnected{JID: j})
	}
	return nil
}

func (f *FakeBackend) Disconnect() {
	f.mu.Lock()
	f.Connected = false
	f.mu.Unlock()
}

func (f *FakeBackend) Logout(context.Context) error {
	f.mu.Lock()
	f.Paired = false
	f.Connected = false
	f.JID = ""
	f.mu.Unlock()
	return nil
}

func (f *FakeBackend) IsConnected() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.Connected }
func (f *FakeBackend) IsPaired() bool    { f.mu.Lock(); defer f.mu.Unlock(); return f.Paired }
func (f *FakeBackend) DeviceInfo() (string, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.JID, f.LID, f.Platform
}
func (f *FakeBackend) OnEvent(fn func(any)) {
	f.mu.Lock()
	f.handlers = append(f.handlers, fn)
	f.mu.Unlock()
}

func (f *FakeBackend) Emit(evt any) {
	f.mu.Lock()
	hs := make([]func(any), len(f.handlers))
	copy(hs, f.handlers)
	f.mu.Unlock()
	for _, h := range hs {
		h(evt)
	}
}

func (f *FakeBackend) SendText(_ context.Context, chatJID, text string) (string, error) {
	f.mu.Lock()
	f.SentTexts = append(f.SentTexts, struct{ Chat, Text string }{chatJID, text})
	f.mu.Unlock()
	return waClient.GenerateMessageID(), nil
}

func (f *FakeBackend) SendFile(_ context.Context, chatJID, localPath, caption string) (string, store.Message, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return "", store.Message{}, err
	}
	_, kind, mimeType := detectMediaKind(localPath)
	id := waClient.GenerateMessageID()
	f.mu.Lock()
	f.SentFiles = append(f.SentFiles, struct{ Chat, Path, Caption string }{chatJID, localPath, caption})
	myJID := f.JID
	f.mu.Unlock()
	return id, store.Message{
		ID:        id,
		ChatJID:   chatJID,
		SenderJID: myJID,
		Timestamp: time.Now().Unix(),
		TextBody:  caption,
		MediaType: kind,
		MediaPath: localPath,
		MediaMime: mimeType,
		MediaSize: info.Size(),
		IsFromMe:  true,
		Status:    "sent",
	}, nil
}

func (f *FakeBackend) SendReply(_ context.Context, chatJID, _, _, _, text string) (string, error) {
	return f.SendText(context.Background(), chatJID, text)
}

func (f *FakeBackend) SendReaction(_ context.Context, _, _ string, _ bool, _ string) (string, error) {
	return waClient.GenerateMessageID(), nil
}

func (f *FakeBackend) MarkRead(_ context.Context, chatJID, _ string, _ []string) error {
	f.mu.Lock()
	f.ReadChats = append(f.ReadChats, chatJID)
	f.mu.Unlock()
	return nil
}

func (f *FakeBackend) DownloadMedia(_ context.Context, msg store.Message, destDir string) (string, error) {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(destDir, msg.ID+".bin")
	if err := os.WriteFile(p, []byte("fake-media-bytes"), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

func (f *FakeBackend) DownloadHistorySync(_ context.Context, notif *wire.HistorySyncNotification) (wire.HistorySync, error) {
	if notif != nil && len(notif.InitialHistBootstrapInlineBytes) > 0 {
		return waClient.DecodeHistorySyncBlob(notif.InitialHistBootstrapInlineBytes)
	}
	return wire.HistorySync{}, nil
}

func (f *FakeBackend) FetchGroupParticipants(_ context.Context, _ string) error { return nil }
