package ipc

import (
	"encoding/json"

	"budgie/internal/store"
)

// Method names for NDJSON Unix socket RPCs.
const (
	MethodDaemonStatus      = "daemon.status"
	MethodDaemonShutdown    = "daemon.shutdown"
	MethodAuthStatus        = "auth.status"
	MethodAuthLogin         = "auth.login"
	MethodAuthLogout        = "auth.logout"
	MethodChatsList         = "chats.list"
	MethodChatsResolve      = "chats.resolve"
	MethodChatsSetDraft     = "chats.draft"
	MethodChatsParticipants = "chats.participants"
	MethodMessagesList      = "messages.list"
	MethodSearch            = "search"
	MethodSend              = "send"
	MethodReply             = "reply"
	MethodReact             = "react"
	MethodRead              = "read"
	MethodMediaDownload     = "media.download"
	MethodEventsSubscribe   = "events.subscribe"
)

// Request is a single newline-delimited JSON RPC frame from client to daemon.
type Request struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is a single newline-delimited JSON frame from daemon to client.
// For streaming methods (events.subscribe, auth.login), Stream=true frames precede Done=true.
type Response struct {
	ID     string          `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Stream bool            `json:"stream,omitempty"`
	Done   bool            `json:"done,omitempty"`
}

// Event is pushed over streaming subscriptions (tail, TUI, auth.login).
type Event struct {
	Type      string          `json:"type"` // message | receipt | typing | qr | pair_success | connected | disconnected | chat_update
	ChatJID   string          `json:"chat_jid,omitempty"`
	ChatName  string          `json:"chat_name,omitempty"`
	Timestamp int64           `json:"timestamp,omitempty"`
	Message   *store.Message  `json:"message,omitempty"`
	QRCode    string          `json:"qr_code,omitempty"`
	QRCodes   []string        `json:"qr_codes,omitempty"`
	Timeout   int             `json:"timeout_sec,omitempty"`
	State     string          `json:"state,omitempty"`
	SenderJID string          `json:"sender_jid,omitempty"`
	MessageID string          `json:"message_id,omitempty"`
	Status    string          `json:"status,omitempty"`
	JID       string          `json:"jid,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// --- Typed RPC parameter & result structs ---

type DaemonStatusResult struct {
	Running     bool   `json:"running"`
	PID         int    `json:"pid"`
	SocketPath  string `json:"socket_path"`
	DBPath      string `json:"db_path"`
	UptimeSec   int64  `json:"uptime_sec"`
	Connected   bool   `json:"connected"`
	Paired      bool   `json:"paired"`
	DeviceJID   string `json:"device_jid,omitempty"`
	QueueDepth  int    `json:"queue_depth"`
	RSSBytes    uint64 `json:"rss_bytes,omitempty"`
}

type AuthStatusResult struct {
	Paired    bool   `json:"paired"`
	Connected bool   `json:"connected"`
	JID       string `json:"jid,omitempty"`
	LID       string `json:"lid,omitempty"`
	Platform  string `json:"platform,omitempty"`
}

type ChatsListParams struct {
	UnreadOnly bool `json:"unread_only,omitempty"`
	Limit      int  `json:"limit,omitempty"`
}

type ChatsResolveParams struct {
	Query string `json:"query"`
}

type ChatsSetDraftParams struct {
	ChatJID string `json:"chat_jid"`
	Draft   string `json:"draft"`
}

type ChatsParticipantsParams struct {
	ChatJID string `json:"chat_jid"`
}

type MessagesListParams struct {
	ChatQuery string `json:"chat_query"`
	Limit     int    `json:"limit,omitempty"`
	SinceTS   int64  `json:"since_ts,omitempty"`
}

type MessagesListResult struct {
	Chat     store.Chat      `json:"chat"`
	Messages []store.Message `json:"messages"`
}

type SearchParams struct {
	Query     string `json:"query"`
	ChatQuery string `json:"chat_query,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type SendParams struct {
	ChatQuery string `json:"chat_query"`
	Text      string `json:"text,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	Caption   string `json:"caption,omitempty"`
}

type SendResult struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
	ChatName  string `json:"chat_name,omitempty"`
	Timestamp int64  `json:"timestamp"`
}

type ReplyParams struct {
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
}

type ReactParams struct {
	MessageID string `json:"message_id"`
	Emoji     string `json:"emoji"`
}

type ReadParams struct {
	ChatQuery string `json:"chat_query"`
}

type MediaDownloadParams struct {
	MessageID string `json:"message_id"`
}

type MediaDownloadResult struct {
	MessageID string `json:"message_id"`
	Path      string `json:"path"`
	Mime      string `json:"mime,omitempty"`
}

type SubscribeParams struct {
	ChatQuery string `json:"chat_query,omitempty"`
}
