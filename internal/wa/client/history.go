package client

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"strings"

	"budgie/internal/store"
	"budgie/internal/wa/wire"
)

// DecodeHistorySyncBlob inflates a zlib-compressed HistorySync payload and unmarshals it.
func DecodeHistorySyncBlob(compressed []byte) (wire.HistorySync, error) {
	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return wire.HistorySync{}, fmt.Errorf("history sync zlib open: %w", err)
	}
	defer zr.Close()
	raw, err := io.ReadAll(zr)
	if err != nil {
		return wire.HistorySync{}, fmt.Errorf("history sync zlib read: %w", err)
	}
	return wire.UnmarshalHistorySync(raw)
}

// IngestHistorySync persists a decoded HistorySync chunk into SQLite in a single batch transaction.
func IngestHistorySync(ctx context.Context, st *store.Store, hs wire.HistorySync) (chatCount int, msgCount int, err error) {
	for _, m := range hs.LIDMappings {
		if m.LID != "" && m.PN != "" {
			lid := m.LID
			if !strings.Contains(lid, "@") {
				lid += "@lid"
			}
			pn := m.PN
			if !strings.Contains(pn, "@") {
				pn += "@s.whatsapp.net"
			}
			_ = st.PutLIDMapping(ctx, lid, pn)
		}
	}
	for _, p := range hs.Pushnames {
		if p.ID != "" && p.Pushname != "" {
			_ = st.UpsertContact(ctx, store.Contact{JID: p.ID, PushName: p.Pushname})
		}
	}

	chats := make([]store.Chat, 0, len(hs.Conversations))
	var msgs []store.Message

	for _, conv := range hs.Conversations {
		chatJID := conv.ID
		if conv.PNJID != "" && conv.LIDJID != "" {
			_ = st.PutLIDMapping(ctx, conv.LIDJID, conv.PNJID)
			chatJID = conv.PNJID
		} else if conv.PNJID != "" {
			if strings.HasSuffix(conv.ID, "@lid") {
				_ = st.PutLIDMapping(ctx, conv.ID, conv.PNJID)
			}
			chatJID = conv.PNJID
		} else if pn, ok := st.ResolvePNFromLID(chatJID); ok {
			chatJID = pn
		}
		if chatJID == "" || chatJID == "status@broadcast" {
			continue
		}
		name := conv.Name
		if name == "" {
			name = conv.DisplayName
		}
		chats = append(chats, store.Chat{
			JID:           chatJID,
			Name:          name,
			IsGroup:       strings.HasSuffix(chatJID, "@g.us"),
			UnreadCount:   int(conv.UnreadCount),
			IsPinned:      conv.Pinned > 0,
			IsMuted:       conv.MuteEndTime > 0,
			MuteEndTS:     int64(conv.MuteEndTime),
			IsArchived:    conv.Archived,
			LastMessageTS: int64(conv.LastMsgTS),
		})

		for _, wmi := range conv.Messages {
			if wmi.Key.ID == "" || wmi.Message == nil {
				continue
			}
			sender := wmi.Participant
			if sender == "" {
				sender = chatJID
			}
			msg := ConvertWireMessage(chatJID, sender, wmi.Key.ID, int64(wmi.MessageTimestamp), wmi.Key.FromMe, wmi.Message)
			if wmi.Status >= 4 {
				msg.Status = "read"
			} else if wmi.Status == 3 {
				msg.Status = "delivered"
			}
			msgs = append(msgs, msg)
		}
	}

	if err := st.BatchIngestMessages(ctx, chats, msgs); err != nil {
		return 0, 0, err
	}
	return len(chats), len(msgs), nil
}

// ConvertWireMessage normalizes a wire.Message into a store.Message with media/quote metadata.
func ConvertWireMessage(chatJID, senderJID, id string, ts int64, fromMe bool, wm *wire.Message) store.Message {
	u := wm.Unwrap()
	m := store.Message{
		ID:        id,
		ChatJID:   chatJID,
		SenderJID: senderJID,
		Timestamp: ts,
		IsFromMe:  fromMe,
		Status:    "sent",
	}
	if u == nil {
		return m
	}

	m.TextBody = u.ExtractText()
	var ci *wire.ContextInfo
	var att *wire.MediaAttachment
	switch {
	case u.ExtendedTextMessage != nil:
		ci = u.ExtendedTextMessage.ContextInfo
	case u.ImageMessage != nil:
		m.MediaType = "image"
		att = u.ImageMessage
		ci = att.ContextInfo
	case u.VideoMessage != nil:
		m.MediaType = "video"
		att = u.VideoMessage
		ci = att.ContextInfo
	case u.AudioMessage != nil:
		m.MediaType = "audio"
		att = u.AudioMessage
		ci = att.ContextInfo
	case u.DocumentMessage != nil:
		m.MediaType = "document"
		att = u.DocumentMessage
		ci = att.ContextInfo
	}
	if att != nil {
		m.MediaMime = att.Mimetype
		m.MediaSize = int64(att.FileLength)
		m.MediaDirectPath = att.DirectPath
		m.MediaKey = att.MediaKey
		m.MediaSHA256 = att.FileSHA256
		m.MediaEncSHA256 = att.FileEncSHA256
	}
	if ci != nil && ci.StanzaID != "" {
		m.ReplyToID = ci.StanzaID
		m.ReplyToSender = ci.Participant
		if ci.QuotedMessage != nil {
			m.ReplyToPreview = ci.QuotedMessage.ExtractText()
		}
	}
	return m
}
