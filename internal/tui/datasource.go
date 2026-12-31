package tui

import (
	"context"
	"time"

	"budgie/internal/ipc"
	"budgie/internal/store"
)

const (
	ipcReadTimeout = 5 * time.Second
	ipcSendTimeout = 25 * time.Second
)

func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// DataSource abstracts daemon IPC calls so the Bubble Tea TUI is 100% testable headlessly.
type DataSource interface {
	Status(ctx context.Context) (ipc.DaemonStatusResult, error)
	ListChats(ctx context.Context, limit int) ([]store.Chat, error)
	ListMessages(ctx context.Context, chatJID string, limit int) ([]store.Message, error)
	ListParticipants(ctx context.Context, groupJID string) ([]store.GroupParticipant, error)
	SearchMessages(ctx context.Context, query string, limit int) ([]store.SearchResult, error)
	SaveDraft(ctx context.Context, chatJID, draft string) error
	SendText(ctx context.Context, chatJID, text string) (ipc.SendResult, error)
	SendReply(ctx context.Context, msgID, text string) (ipc.SendResult, error)
	SendReaction(ctx context.Context, msgID, emoji string) error
	MarkRead(ctx context.Context, chatJID string) error
	DownloadMedia(ctx context.Context, msgID string) (ipc.MediaDownloadResult, error)
	Subscribe(ctx context.Context) (<-chan ipc.Event, error)
}

// IPCDataSource implements DataSource over the NDJSON Unix domain socket.
type IPCDataSource struct {
	cli *ipc.Client
}

func NewIPCDataSource(socketPath string) *IPCDataSource {
	return &IPCDataSource{cli: ipc.NewClient(socketPath)}
}

func (s *IPCDataSource) Status(ctx context.Context) (ipc.DaemonStatusResult, error) {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var res ipc.DaemonStatusResult
	err := s.cli.Call(tctx, ipc.MethodDaemonStatus, nil, &res)
	return res, err
}

func (s *IPCDataSource) ListChats(ctx context.Context, limit int) ([]store.Chat, error) {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var out []store.Chat
	err := s.cli.Call(tctx, ipc.MethodChatsList, ipc.ChatsListParams{Limit: limit}, &out)
	return out, err
}

func (s *IPCDataSource) ListMessages(ctx context.Context, chatJID string, limit int) ([]store.Message, error) {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var res ipc.MessagesListResult
	err := s.cli.Call(tctx, ipc.MethodMessagesList, ipc.MessagesListParams{ChatQuery: chatJID, Limit: limit}, &res)
	return res.Messages, err
}

func (s *IPCDataSource) ListParticipants(ctx context.Context, groupJID string) ([]store.GroupParticipant, error) {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var out []store.GroupParticipant
	err := s.cli.Call(tctx, ipc.MethodChatsParticipants, ipc.ChatsParticipantsParams{ChatJID: groupJID}, &out)
	return out, err
}

func (s *IPCDataSource) SearchMessages(ctx context.Context, query string, limit int) ([]store.SearchResult, error) {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var out []store.SearchResult
	err := s.cli.Call(tctx, ipc.MethodSearch, ipc.SearchParams{Query: query, Limit: limit}, &out)
	return out, err
}

func (s *IPCDataSource) SaveDraft(ctx context.Context, chatJID, draft string) error {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var res map[string]bool
	return s.cli.Call(tctx, ipc.MethodChatsSetDraft, ipc.ChatsSetDraftParams{ChatJID: chatJID, Draft: draft}, &res)
}

func (s *IPCDataSource) SendText(ctx context.Context, chatJID, text string) (ipc.SendResult, error) {
	tctx, cancel := withTimeout(ctx, ipcSendTimeout)
	defer cancel()
	var res ipc.SendResult
	err := s.cli.Call(tctx, ipc.MethodSend, ipc.SendParams{ChatQuery: chatJID, Text: text}, &res)
	return res, err
}

func (s *IPCDataSource) SendReply(ctx context.Context, msgID, text string) (ipc.SendResult, error) {
	tctx, cancel := withTimeout(ctx, ipcSendTimeout)
	defer cancel()
	var res ipc.SendResult
	err := s.cli.Call(tctx, ipc.MethodReply, ipc.ReplyParams{MessageID: msgID, Text: text}, &res)
	return res, err
}

func (s *IPCDataSource) SendReaction(ctx context.Context, msgID, emoji string) error {
	tctx, cancel := withTimeout(ctx, ipcSendTimeout)
	defer cancel()
	var res ipc.SendResult
	return s.cli.Call(tctx, ipc.MethodReact, ipc.ReactParams{MessageID: msgID, Emoji: emoji}, &res)
}

func (s *IPCDataSource) MarkRead(ctx context.Context, chatJID string) error {
	tctx, cancel := withTimeout(ctx, ipcReadTimeout)
	defer cancel()
	var res map[string]any
	return s.cli.Call(tctx, ipc.MethodRead, ipc.ReadParams{ChatQuery: chatJID}, &res)
}

func (s *IPCDataSource) DownloadMedia(ctx context.Context, msgID string) (ipc.MediaDownloadResult, error) {
	tctx, cancel := withTimeout(ctx, ipcSendTimeout)
	defer cancel()
	var res ipc.MediaDownloadResult
	err := s.cli.Call(tctx, ipc.MethodMediaDownload, ipc.MediaDownloadParams{MessageID: msgID}, &res)
	return res, err
}

func (s *IPCDataSource) Subscribe(ctx context.Context) (<-chan ipc.Event, error) {
	ch := make(chan ipc.Event, 64)
	go func() {
		defer close(ch)
		_ = s.cli.Stream(ctx, ipc.MethodEventsSubscribe, ipc.SubscribeParams{}, func(evt ipc.Event) error {
			select {
			case ch <- evt:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	return ch, nil
}
