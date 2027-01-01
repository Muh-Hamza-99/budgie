package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrNotFound is returned when a requested entity does not exist.
var ErrNotFound = errors.New("not found")

// AmbiguousMatchError is returned when a fuzzy chat query matches multiple chats closely.
type AmbiguousMatchError struct {
	Query      string
	Candidates []Chat
}

func (e *AmbiguousMatchError) Error() string {
	names := make([]string, 0, len(e.Candidates))
	for _, c := range e.Candidates {
		label := c.Name
		if label == "" {
			label = c.JID
		}
		names = append(names, fmt.Sprintf("%s (%s)", label, c.JID))
	}
	return fmt.Sprintf("ambiguous chat %q; matches: %s", e.Query, strings.Join(names, ", "))
}

// UpsertChat inserts or updates a chat row, preserving existing non-empty fields when incoming values are empty.
func (s *Store) UpsertChat(ctx context.Context, c Chat) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `
		INSERT INTO chats (
			jid, name, is_group, unread_count, is_pinned, is_muted, mute_end_ts,
			is_archived, last_message_ts, last_message_preview, draft_text
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE chats.name END,
			is_group = CASE WHEN excluded.is_group = 1 THEN 1 ELSE chats.is_group END,
			unread_count = CASE WHEN excluded.unread_count > chats.unread_count THEN excluded.unread_count ELSE chats.unread_count END,
			is_pinned = excluded.is_pinned,
			is_muted = excluded.is_muted,
			mute_end_ts = excluded.mute_end_ts,
			is_archived = excluded.is_archived,
			last_message_ts = MAX(chats.last_message_ts, excluded.last_message_ts),
			last_message_preview = CASE
				WHEN excluded.last_message_ts >= chats.last_message_ts AND excluded.last_message_preview <> ''
				THEN excluded.last_message_preview
				ELSE chats.last_message_preview
			END
	`,
		c.JID, c.Name, boolToInt(c.IsGroup), c.UnreadCount, boolToInt(c.IsPinned),
		boolToInt(c.IsMuted), c.MuteEndTS, boolToInt(c.IsArchived),
		c.LastMessageTS, c.LastMessagePreview, c.DraftText,
	)
	if err == nil {
		s.cacheChatName(c)
	}
	return err
}

// UpdateChatFlags updates pin/mute/archive/unread state from App State sync or user actions.
func (s *Store) SetChatPinned(ctx context.Context, jid string, pinned bool) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `UPDATE chats SET is_pinned = ? WHERE jid = ?`, boolToInt(pinned), jid)
	return err
}

func (s *Store) SetChatMuted(ctx context.Context, jid string, muted bool, endTS int64) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `UPDATE chats SET is_muted = ?, mute_end_ts = ? WHERE jid = ?`, boolToInt(muted), endTS, jid)
	return err
}

func (s *Store) SetChatArchived(ctx context.Context, jid string, archived bool) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `UPDATE chats SET is_archived = ? WHERE jid = ?`, boolToInt(archived), jid)
	return err
}

func (s *Store) SetChatUnread(ctx context.Context, jid string, count int) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `UPDATE chats SET unread_count = ? WHERE jid = ?`, count, jid)
	return err
}

// SetChatDraft persists the unsent composer draft for a chat.
func (s *Store) SetChatDraft(ctx context.Context, jid, draft string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `UPDATE chats SET draft_text = ? WHERE jid = ?`, draft, jid)
	return err
}

// GetChat fetches a single chat by exact JID.
func (s *Store) GetChat(ctx context.Context, jid string) (Chat, error) {
	var c Chat
	var isGroup, isPinned, isMuted, isArchived int
	err := s.rdb.QueryRowContext(ctx, `
		SELECT jid, name, is_group, unread_count, is_pinned, is_muted, mute_end_ts,
		       is_archived, last_message_ts, last_message_preview, draft_text
		FROM chats WHERE jid = ?
	`, jid).Scan(
		&c.JID, &c.Name, &isGroup, &c.UnreadCount, &isPinned, &isMuted, &c.MuteEndTS,
		&isArchived, &c.LastMessageTS, &c.LastMessagePreview, &c.DraftText,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrNotFound
	}
	if err != nil {
		return Chat{}, err
	}
	c.IsGroup = isGroup == 1
	c.IsPinned = isPinned == 1
	c.IsMuted = isMuted == 1
	c.IsArchived = isArchived == 1
	if !c.IsGroup && (c.Name == "" || c.Name == c.JID || isPlaceholderName(c.Name)) {
		if resolved := s.ResolveDisplayName(c.JID); resolved != "" && resolved != c.JID {
			c.Name = resolved
		}
	}
	c.LastMessagePreview = s.ResolveMentions(c.LastMessagePreview)
	return c, nil
}

// ListChats returns chats sorted by pinned first, then most recent activity.
func (s *Store) ListChats(ctx context.Context, unreadOnly bool, limit int) ([]Chat, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `
		SELECT jid, name, is_group, unread_count, is_pinned, is_muted, mute_end_ts,
		       is_archived, last_message_ts, last_message_preview, draft_text
		FROM chats
	`
	if unreadOnly {
		q += ` WHERE unread_count > 0`
	}
	q += ` ORDER BY is_pinned DESC, last_message_ts DESC LIMIT ?`

	rows, err := s.rdb.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Chat
	for rows.Next() {
		var c Chat
		var isGroup, isPinned, isMuted, isArchived int
		if err := rows.Scan(
			&c.JID, &c.Name, &isGroup, &c.UnreadCount, &isPinned, &isMuted, &c.MuteEndTS,
			&isArchived, &c.LastMessageTS, &c.LastMessagePreview, &c.DraftText,
		); err != nil {
			return nil, err
		}
		c.IsGroup = isGroup == 1
		c.IsPinned = isPinned == 1
		c.IsMuted = isMuted == 1
		c.IsArchived = isArchived == 1
		if !c.IsGroup && (c.Name == "" || c.Name == c.JID || isPlaceholderName(c.Name)) {
			if resolved := s.ResolveDisplayName(c.JID); resolved != "" && resolved != c.JID {
				c.Name = resolved
			}
		}
		c.LastMessagePreview = s.ResolveMentions(c.LastMessagePreview)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ResolveChat resolves an exact JID, exact case-insensitive name, or fuzzy match.
// If multiple chats tie for the best non-exact match, it returns *AmbiguousMatchError.
func (s *Store) ResolveChat(ctx context.Context, query string) (Chat, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return Chat{}, ErrNotFound
	}
	if strings.Contains(q, "@") {
		if c, err := s.GetChat(ctx, q); err == nil {
			return c, nil
		}
	}

	chats, err := s.ListChats(ctx, false, 1000)
	if err != nil {
		return Chat{}, err
	}
	ql := strings.ToLower(q)

	type scored struct {
		chat  Chat
		score int
	}
	var matches []scored
	for _, c := range chats {
		nameL := strings.ToLower(c.Name)
		jidL := strings.ToLower(c.JID)
		userL := jidL
		if idx := strings.IndexByte(userL, '@'); idx > 0 {
			userL = userL[:idx]
		}

		score := 0
		switch {
		case jidL == ql || userL == ql:
			score = 1000
		case nameL == ql && nameL != "":
			score = 950
		case strings.HasPrefix(nameL, ql) && nameL != "":
			score = 800 - (len(nameL) - len(ql))
		case strings.Contains(nameL, ql) && nameL != "":
			score = 600 - (len(nameL) - len(ql))
		case strings.Contains(userL, ql):
			score = 500 - (len(userL) - len(ql))
		default:
			if fs := fuzzySubsequenceScore(ql, nameL); fs > 0 {
				score = 200 + fs
			}
		}
		if score > 0 {
			matches = append(matches, scored{chat: c, score: score})
		}
	}

	if len(matches) == 0 {
		return Chat{}, fmt.Errorf("%w: no chat matching %q", ErrNotFound, query)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].chat.LastMessageTS > matches[j].chat.LastMessageTS
	})

	best := matches[0]
	if best.score >= 950 {
		return best.chat, nil
	}
	// Check ambiguity: multiple close candidates within 25 points.
	var tied []Chat
	for _, m := range matches {
		if best.score-m.score <= 25 {
			tied = append(tied, m.chat)
		}
	}
	if len(tied) > 1 {
		if len(tied) > 5 {
			tied = tied[:5]
		}
		return Chat{}, &AmbiguousMatchError{Query: query, Candidates: tied}
	}
	return best.chat, nil
}

// fuzzySubsequenceScore scores whether all runes of needle appear in order in haystack.
func fuzzySubsequenceScore(needle, haystack string) int {
	if needle == "" || haystack == "" {
		return 0
	}
	nr := []rune(needle)
	hr := []rune(haystack)
	ni := 0
	consecutive := 0
	score := 0
	for _, ch := range hr {
		if ni < len(nr) && ch == nr[ni] {
			ni++
			consecutive++
			score += 10 + consecutive*5
		} else {
			consecutive = 0
		}
	}
	if ni < len(nr) {
		return 0
	}
	return score
}

// UpsertMessage inserts or updates a single message and updates its parent chat summary.
func (s *Store) UpsertMessage(ctx context.Context, m Message, incrementUnread bool) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := upsertMessageTx(ctx, tx, m, incrementUnread); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// BatchIngestMessages writes a slice of chats and messages in a single SQLite transaction
// using prepared statements (critical for fast HistorySync ingestion without SQL re-parsing).
func (s *Store) BatchIngestMessages(ctx context.Context, chats []Chat, msgs []Message) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	chatStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO chats (
			jid, name, is_group, unread_count, is_pinned, is_muted, mute_end_ts,
			is_archived, last_message_ts, last_message_preview, draft_text
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE chats.name END,
			is_group = CASE WHEN excluded.is_group = 1 THEN 1 ELSE chats.is_group END,
			unread_count = CASE WHEN excluded.unread_count > chats.unread_count THEN excluded.unread_count ELSE chats.unread_count END,
			is_pinned = excluded.is_pinned,
			is_muted = excluded.is_muted,
			is_archived = excluded.is_archived,
			last_message_ts = MAX(chats.last_message_ts, excluded.last_message_ts),
			last_message_preview = CASE
				WHEN excluded.last_message_ts >= chats.last_message_ts AND excluded.last_message_preview <> ''
				THEN excluded.last_message_preview
				ELSE chats.last_message_preview
			END
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer chatStmt.Close()

	// Track per-chat latest timestamp/preview in memory so we only upsert each chat once.
	chatMap := make(map[string]Chat, len(chats))
	for _, c := range chats {
		chatMap[c.JID] = c
	}
	for _, m := range msgs {
		c, ok := chatMap[m.ChatJID]
		if !ok {
			c = Chat{JID: m.ChatJID, IsGroup: strings.HasSuffix(m.ChatJID, "@g.us")}
		}
		if m.Timestamp >= c.LastMessageTS {
			c.LastMessageTS = m.Timestamp
			prev := m.TextBody
			if prev == "" && m.MediaType != "" {
				prev = "[" + m.MediaType + "]"
			}
			if len(prev) > 120 {
				prev = prev[:120]
			}
			if prev != "" {
				c.LastMessagePreview = prev
			}
		}
		chatMap[m.ChatJID] = c
	}
	for _, c := range chatMap {
		if _, err := chatStmt.ExecContext(ctx,
			c.JID, c.Name, boolToInt(c.IsGroup), c.UnreadCount, boolToInt(c.IsPinned),
			boolToInt(c.IsMuted), c.MuteEndTS, boolToInt(c.IsArchived),
			c.LastMessageTS, c.LastMessagePreview, c.DraftText,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("batch upsert chat %s: %w", c.JID, err)
		}
	}

	msgStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO messages (
			id, chat_jid, sender_jid, timestamp, text_body,
			media_type, media_path, media_mime, media_size,
			media_direct_path, media_key, media_sha256, media_enc_sha256,
			reply_to_id, reply_to_sender, reply_to_preview,
			is_from_me, status, is_deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(chat_jid, id) DO UPDATE SET
			text_body = CASE WHEN excluded.text_body <> '' THEN excluded.text_body ELSE messages.text_body END,
			media_path = CASE WHEN excluded.media_path <> '' THEN excluded.media_path ELSE messages.media_path END,
			status = CASE WHEN excluded.status <> '' THEN excluded.status ELSE messages.status END,
			is_deleted = MAX(messages.is_deleted, excluded.is_deleted)
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer msgStmt.Close()

	for _, m := range msgs {
		st := m.Status
		if st == "" {
			st = "sent"
		}
		if _, err := msgStmt.ExecContext(ctx,
			m.ID, m.ChatJID, m.SenderJID, m.Timestamp, m.TextBody,
			m.MediaType, m.MediaPath, m.MediaMime, m.MediaSize,
			m.MediaDirectPath, m.MediaKey, m.MediaSHA256, m.MediaEncSHA256,
			m.ReplyToID, m.ReplyToSender, m.ReplyToPreview,
			boolToInt(m.IsFromMe), st, boolToInt(m.IsDeleted),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("batch upsert msg %s: %w", m.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, c := range chatMap {
		s.cacheChatName(c)
	}
	return nil
}

func upsertMessageTx(ctx context.Context, tx *sql.Tx, m Message, incrementUnread bool) error {
	if m.Status == "" {
		m.Status = "sent"
	}
	preview := m.TextBody
	if preview == "" && m.MediaType != "" {
		preview = "[" + m.MediaType + "]"
	}
	if len(preview) > 120 {
		preview = preview[:120]
	}

	// Ensure parent chat exists (FK constraint).
	isGroup := strings.HasSuffix(m.ChatJID, "@g.us")
	unreadDelta := 0
	if incrementUnread && !m.IsFromMe {
		unreadDelta = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chats (jid, name, is_group, unread_count, last_message_ts, last_message_preview)
		VALUES (?, '', ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			unread_count = chats.unread_count + ?,
			last_message_ts = MAX(chats.last_message_ts, excluded.last_message_ts),
			last_message_preview = CASE
				WHEN excluded.last_message_ts >= chats.last_message_ts AND excluded.last_message_preview <> ''
				THEN excluded.last_message_preview
				ELSE chats.last_message_preview
			END
	`, m.ChatJID, boolToInt(isGroup), unreadDelta, m.Timestamp, preview, unreadDelta); err != nil {
		return err
	}

	_, err := tx.ExecContext(ctx, `
		INSERT INTO messages (
			id, chat_jid, sender_jid, timestamp, text_body,
			media_type, media_path, media_mime, media_size,
			media_direct_path, media_key, media_sha256, media_enc_sha256,
			reply_to_id, reply_to_sender, reply_to_preview,
			is_from_me, status, is_deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(chat_jid, id) DO UPDATE SET
			text_body = CASE WHEN excluded.text_body <> '' THEN excluded.text_body ELSE messages.text_body END,
			media_path = CASE WHEN excluded.media_path <> '' THEN excluded.media_path ELSE messages.media_path END,
			status = CASE WHEN excluded.status <> '' THEN excluded.status ELSE messages.status END,
			is_deleted = MAX(messages.is_deleted, excluded.is_deleted)
	`,
		m.ID, m.ChatJID, m.SenderJID, m.Timestamp, m.TextBody,
		m.MediaType, m.MediaPath, m.MediaMime, m.MediaSize,
		m.MediaDirectPath, m.MediaKey, m.MediaSHA256, m.MediaEncSHA256,
		m.ReplyToID, m.ReplyToSender, m.ReplyToPreview,
		boolToInt(m.IsFromMe), m.Status, boolToInt(m.IsDeleted),
	)
	return err
}

// UpdateMessageStatus updates delivery/read status (never downgrading read -> delivered -> sent).
func (s *Store) UpdateMessageStatus(ctx context.Context, chatJID, msgID, status string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	rank := statusRank(status)
	_, err := s.wdb.ExecContext(ctx, `
		UPDATE messages
		SET status = ?
		WHERE chat_jid = ? AND id = ?
		  AND (CASE status WHEN 'read' THEN 3 WHEN 'delivered' THEN 2 WHEN 'sent' THEN 1 ELSE 0 END) < ?
	`, status, chatJID, msgID, rank)
	return err
}

func statusRank(st string) int {
	switch st {
	case "read":
		return 3
	case "delivered":
		return 2
	case "sent":
		return 1
	default:
		return 0
	}
}

// UpdateMessageMediaPath records the local cached file path after lazy media download.
func (s *Store) UpdateMessageMediaPath(ctx context.Context, chatJID, msgID, localPath string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `UPDATE messages SET media_path = ? WHERE chat_jid = ? AND id = ?`, localPath, chatJID, msgID)
	return err
}

// DeleteMessage deletes a message row (firing the FTS5 delete trigger).
func (s *Store) DeleteMessage(ctx context.Context, chatJID, msgID string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `DELETE FROM messages WHERE chat_jid = ? AND id = ?`, chatJID, msgID)
	return err
}

// GetMessageByID looks up a message by its WhatsApp message ID.
func (s *Store) GetMessageByID(ctx context.Context, msgID string) (Message, error) {
	var m Message
	var fromMe, isDel int
	err := s.rdb.QueryRowContext(ctx, `
		SELECT id, chat_jid, sender_jid, timestamp, text_body,
		       media_type, media_path, media_mime, media_size,
		       media_direct_path, media_key, media_sha256, media_enc_sha256,
		       reply_to_id, reply_to_sender, reply_to_preview,
		       is_from_me, status, is_deleted
		FROM messages WHERE id = ? LIMIT 1
	`, msgID).Scan(
		&m.ID, &m.ChatJID, &m.SenderJID, &m.Timestamp, &m.TextBody,
		&m.MediaType, &m.MediaPath, &m.MediaMime, &m.MediaSize,
		&m.MediaDirectPath, &m.MediaKey, &m.MediaSHA256, &m.MediaEncSHA256,
		&m.ReplyToID, &m.ReplyToSender, &m.ReplyToPreview,
		&fromMe, &m.Status, &isDel,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	m.IsFromMe = fromMe == 1
	m.IsDeleted = isDel == 1
	return m, nil
}

// ListMessages fetches the most recent messages for a chat in chronological (oldest-first) order.
func (s *Store) ListMessages(ctx context.Context, chatJID string, limit int, sinceTS int64) ([]Message, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.rdb.QueryContext(ctx, `
		SELECT id, chat_jid, sender_jid, timestamp, text_body,
		       media_type, media_path, media_mime, media_size,
		       media_direct_path, media_key, media_sha256, media_enc_sha256,
		       reply_to_id, reply_to_sender, reply_to_preview,
		       is_from_me, status, is_deleted
		FROM messages
		WHERE chat_jid = ? AND timestamp >= ?
		ORDER BY timestamp DESC, rowid DESC
		LIMIT ?
	`, chatJID, sinceTS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var msgs []Message
	msgIndex := make(map[string]int)
	for rows.Next() {
		var m Message
		var fromMe, isDel int
		if err := rows.Scan(
			&m.ID, &m.ChatJID, &m.SenderJID, &m.Timestamp, &m.TextBody,
			&m.MediaType, &m.MediaPath, &m.MediaMime, &m.MediaSize,
			&m.MediaDirectPath, &m.MediaKey, &m.MediaSHA256, &m.MediaEncSHA256,
			&m.ReplyToID, &m.ReplyToSender, &m.ReplyToPreview,
			&fromMe, &m.Status, &isDel,
		); err != nil {
			return nil, err
		}
		m.IsFromMe = fromMe == 1
		m.IsDeleted = isDel == 1
		if m.IsFromMe {
			m.SenderName = "You"
		} else {
			m.SenderName = s.ResolveDisplayName(m.SenderJID)
		}
		if m.ReplyToSender != "" {
			m.ReplyToSenderName = s.ResolveDisplayName(m.ReplyToSender)
		}
		m.TextBody = s.ResolveMentions(m.TextBody)
		m.ReplyToPreview = s.ResolveMentions(m.ReplyToPreview)
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Reverse into chronological order.
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	for i := range msgs {
		msgIndex[msgs[i].ID] = i
	}

	// Attach reactions in one query.
	if len(msgs) > 0 {
		rrows, err := s.rdb.QueryContext(ctx, `
			SELECT chat_jid, message_id, sender_jid, emoji, timestamp
			FROM reactions WHERE chat_jid = ?
			ORDER BY timestamp ASC
		`, chatJID)
		if err == nil {
			defer rrows.Close()
			for rrows.Next() {
				var r Reaction
				if err := rrows.Scan(&r.ChatJID, &r.MessageID, &r.SenderJID, &r.Emoji, &r.Timestamp); err == nil {
					if idx, ok := msgIndex[r.MessageID]; ok {
						msgs[idx].Reactions = append(msgs[idx].Reactions, r)
					}
				}
			}
		}
	}

	return msgs, nil
}

// UpsertReaction adds, updates, or removes (when emoji == "") a reaction.
func (s *Store) UpsertReaction(ctx context.Context, r Reaction) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	if r.Emoji == "" {
		_, err := s.wdb.ExecContext(ctx,
			`DELETE FROM reactions WHERE chat_jid = ? AND message_id = ? AND sender_jid = ?`,
			r.ChatJID, r.MessageID, r.SenderJID,
		)
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `
		INSERT INTO reactions (chat_jid, message_id, sender_jid, emoji, timestamp)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(chat_jid, message_id, sender_jid) DO UPDATE SET
			emoji = excluded.emoji,
			timestamp = excluded.timestamp
	`, r.ChatJID, r.MessageID, r.SenderJID, r.Emoji, r.Timestamp)
	return err
}

// SearchMessages executes an FTS5 full-text query, optionally scoped to a single chat JID.
func (s *Store) SearchMessages(ctx context.Context, query string, chatJID string, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		limit = 25
	}
	ftsQuery := sanitizeFTSQuery(query)
	if ftsQuery == "" {
		return nil, nil
	}

	var rows *sql.Rows
	var err error
	if chatJID != "" {
		rows, err = s.rdb.QueryContext(ctx, `
			SELECT m.id, m.chat_jid, COALESCE(c.name, ''), m.sender_jid, m.timestamp, m.text_body,
			       snippet(messages_fts, 0, '[', ']', '...', 16), m.is_from_me
			FROM messages_fts
			JOIN messages m ON m.rowid = messages_fts.rowid
			LEFT JOIN chats c ON c.jid = m.chat_jid
			WHERE messages_fts MATCH ? AND m.chat_jid = ?
			ORDER BY m.timestamp DESC
			LIMIT ?
		`, ftsQuery, chatJID, limit)
	} else {
		rows, err = s.rdb.QueryContext(ctx, `
			SELECT m.id, m.chat_jid, COALESCE(c.name, ''), m.sender_jid, m.timestamp, m.text_body,
			       snippet(messages_fts, 0, '[', ']', '...', 16), m.is_from_me
			FROM messages_fts
			JOIN messages m ON m.rowid = messages_fts.rowid
			LEFT JOIN chats c ON c.jid = m.chat_jid
			WHERE messages_fts MATCH ?
			ORDER BY m.timestamp DESC
			LIMIT ?
		`, ftsQuery, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SearchResult
	for rows.Next() {
		var r SearchResult
		var fromMe int
		if err := rows.Scan(&r.MessageID, &r.ChatJID, &r.ChatName, &r.SenderJID, &r.Timestamp, &r.TextBody, &r.Snippet, &fromMe); err != nil {
			return nil, err
		}
		r.IsFromMe = fromMe == 1
		if r.IsFromMe {
			r.SenderName = "You"
		} else {
			r.SenderName = s.ResolveDisplayName(r.SenderJID)
		}
		r.TextBody = s.ResolveMentions(r.TextBody)
		r.Snippet = s.ResolveMentions(r.Snippet)
		out = append(out, r)
	}
	return out, rows.Err()
}

// sanitizeFTSQuery safely quotes bare tokens so punctuation or FTS5 operators don't cause syntax errors.
func sanitizeFTSQuery(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		cleaned := strings.ReplaceAll(f, `"`, `""`)
		parts = append(parts, `"`+cleaned+`"`)
	}
	return strings.Join(parts, " ")
}

// UpsertContact saves contact metadata and updates the matching chat name if empty.
func (s *Store) UpsertContact(ctx context.Context, c Contact) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO contacts (jid, lid, push_name, full_name, business_name, updated_at)
		VALUES (?, ?, ?, ?, ?, unixepoch())
		ON CONFLICT(jid) DO UPDATE SET
			lid = CASE WHEN excluded.lid <> '' THEN excluded.lid ELSE contacts.lid END,
			push_name = CASE WHEN excluded.push_name <> '' THEN excluded.push_name ELSE contacts.push_name END,
			full_name = CASE WHEN excluded.full_name <> '' THEN excluded.full_name ELSE contacts.full_name END,
			business_name = CASE WHEN excluded.business_name <> '' THEN excluded.business_name ELSE contacts.business_name END,
			updated_at = unixepoch()
	`, c.JID, c.LID, c.PushName, c.FullName, c.BusinessName); err != nil {
		_ = tx.Rollback()
		return err
	}
	if name := c.DisplayName(); name != "" && name != c.JID {
		_, _ = tx.ExecContext(ctx, `UPDATE chats SET name = ? WHERE jid = ? AND (name = '' OR name = jid)`, name, c.JID)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.cacheContactName(c)
	return nil
}

// ReplaceGroupParticipants atomically updates the participant list for a group chat.
func (s *Store) ReplaceGroupParticipants(ctx context.Context, groupJID string, participants []GroupParticipant) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM group_participants WHERE group_jid = ?`, groupJID); err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, p := range participants {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO group_participants (group_jid, participant_jid, role) VALUES (?, ?, ?)`,
			groupJID, p.ParticipantJID, p.Role,
		); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// ListGroupParticipants returns members of a group with resolved display names (for @ mentions).
func (s *Store) ListGroupParticipants(ctx context.Context, groupJID string) ([]GroupParticipant, error) {
	rows, err := s.rdb.QueryContext(ctx, `
		SELECT gp.group_jid, gp.participant_jid, gp.role,
		       COALESCE(NULLIF(c.full_name, ''), NULLIF(c.business_name, ''), NULLIF(c.push_name, ''), gp.participant_jid)
		FROM group_participants gp
		LEFT JOIN contacts c ON c.jid = gp.participant_jid
		WHERE gp.group_jid = ?
		ORDER BY 4 ASC
	`, groupJID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []GroupParticipant
	for rows.Next() {
		var p GroupParticipant
		if err := rows.Scan(&p.GroupJID, &p.ParticipantJID, &p.Role, &p.DisplayName); err != nil {
			return nil, err
		}
		if p.DisplayName == "" || p.DisplayName == p.ParticipantJID || isPlaceholderName(p.DisplayName) {
			p.DisplayName = s.ResolveDisplayName(p.ParticipantJID)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
