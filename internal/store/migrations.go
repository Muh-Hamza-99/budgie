package store

import (
	"context"
	"database/sql"
	"fmt"
)

type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "initial_schema",
		sql: `
-- Protocol device & cryptographic state
CREATE TABLE IF NOT EXISTS wa_device (
	id                  INTEGER PRIMARY KEY CHECK (id = 1),
	jid                 TEXT NOT NULL DEFAULT '',
	lid                 TEXT NOT NULL DEFAULT '',
	registration_id     INTEGER NOT NULL DEFAULT 0,
	noise_priv          BLOB,
	noise_pub           BLOB,
	identity_priv       BLOB,
	identity_pub        BLOB,
	signed_prekey_id    INTEGER NOT NULL DEFAULT 0,
	signed_prekey_priv  BLOB,
	signed_prekey_pub   BLOB,
	signed_prekey_sig   BLOB,
	adv_secret          BLOB,
	adv_details         BLOB,
	adv_account_sig     BLOB,
	adv_account_sig_key BLOB,
	adv_device_sig      BLOB,
	push_name           TEXT NOT NULL DEFAULT '',
	platform            TEXT NOT NULL DEFAULT '',
	routing_info        BLOB
);

CREATE TABLE IF NOT EXISTS wa_identities (
	address      TEXT PRIMARY KEY,
	identity_key BLOB NOT NULL
);

CREATE TABLE IF NOT EXISTS wa_prekeys (
	key_id   INTEGER PRIMARY KEY,
	priv     BLOB NOT NULL,
	pub      BLOB NOT NULL,
	uploaded INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS wa_sessions (
	address    TEXT PRIMARY KEY,
	record     BLOB NOT NULL,
	updated_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS wa_sender_keys (
	group_jid  TEXT NOT NULL,
	sender_id  TEXT NOT NULL,
	record     BLOB NOT NULL,
	updated_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (group_jid, sender_id)
);

CREATE TABLE IF NOT EXISTS wa_app_state_keys (
	key_id      BLOB PRIMARY KEY,
	key_data    BLOB NOT NULL,
	timestamp   INTEGER NOT NULL DEFAULT 0,
	fingerprint BLOB
);

CREATE TABLE IF NOT EXISTS wa_app_state_versions (
	name    TEXT PRIMARY KEY,
	version INTEGER NOT NULL DEFAULT 0,
	hash    BLOB NOT NULL
);

CREATE TABLE IF NOT EXISTS wa_app_state_macs (
	name      TEXT NOT NULL,
	index_mac BLOB NOT NULL,
	value_mac BLOB NOT NULL,
	PRIMARY KEY (name, index_mac)
);

CREATE TABLE IF NOT EXISTS wa_lid_map (
	lid TEXT PRIMARY KEY,
	pn  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_wa_lid_map_pn ON wa_lid_map(pn);

CREATE TABLE IF NOT EXISTS wa_device_list_cache (
	user_jid     TEXT PRIMARY KEY,
	devices_json TEXT NOT NULL,
	dhash        TEXT NOT NULL DEFAULT '',
	updated_at   INTEGER NOT NULL DEFAULT 0
);

-- Application tables
CREATE TABLE IF NOT EXISTS chats (
	jid                  TEXT PRIMARY KEY,
	name                 TEXT NOT NULL DEFAULT '',
	is_group             INTEGER NOT NULL DEFAULT 0,
	unread_count         INTEGER NOT NULL DEFAULT 0,
	is_pinned            INTEGER NOT NULL DEFAULT 0,
	is_muted             INTEGER NOT NULL DEFAULT 0,
	mute_end_ts          INTEGER NOT NULL DEFAULT 0,
	is_archived          INTEGER NOT NULL DEFAULT 0,
	last_message_ts      INTEGER NOT NULL DEFAULT 0,
	last_message_preview TEXT NOT NULL DEFAULT '',
	draft_text           TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_chats_sort ON chats(is_pinned DESC, last_message_ts DESC);

CREATE TABLE IF NOT EXISTS messages (
	id                TEXT NOT NULL,
	chat_jid          TEXT NOT NULL REFERENCES chats(jid) ON DELETE CASCADE,
	sender_jid        TEXT NOT NULL DEFAULT '',
	timestamp         INTEGER NOT NULL,
	text_body         TEXT NOT NULL DEFAULT '',
	media_type        TEXT NOT NULL DEFAULT '',
	media_path        TEXT NOT NULL DEFAULT '',
	media_mime        TEXT NOT NULL DEFAULT '',
	media_size        INTEGER NOT NULL DEFAULT 0,
	media_direct_path TEXT NOT NULL DEFAULT '',
	media_key         BLOB,
	media_sha256      BLOB,
	media_enc_sha256  BLOB,
	reply_to_id       TEXT NOT NULL DEFAULT '',
	reply_to_sender   TEXT NOT NULL DEFAULT '',
	reply_to_preview  TEXT NOT NULL DEFAULT '',
	is_from_me        INTEGER NOT NULL DEFAULT 0,
	status            TEXT NOT NULL DEFAULT 'sent',
	is_deleted        INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat_jid, id)
);
CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_messages_id ON messages(id);

CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
	text_body,
	content='messages',
	content_rowid='rowid',
	tokenize='unicode61'
);

CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts(rowid, text_body) VALUES (new.rowid, new.text_body);
END;

CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, text_body) VALUES ('delete', old.rowid, old.text_body);
END;

CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE OF text_body ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, text_body) VALUES ('delete', old.rowid, old.text_body);
	INSERT INTO messages_fts(rowid, text_body) VALUES (new.rowid, new.text_body);
END;

CREATE TABLE IF NOT EXISTS reactions (
	chat_jid   TEXT NOT NULL,
	message_id TEXT NOT NULL,
	sender_jid TEXT NOT NULL,
	emoji      TEXT NOT NULL,
	timestamp  INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, message_id, sender_jid)
);
CREATE INDEX IF NOT EXISTS idx_reactions_msg ON reactions(chat_jid, message_id);

CREATE TABLE IF NOT EXISTS contacts (
	jid           TEXT PRIMARY KEY,
	lid           TEXT NOT NULL DEFAULT '',
	push_name     TEXT NOT NULL DEFAULT '',
	full_name     TEXT NOT NULL DEFAULT '',
	business_name TEXT NOT NULL DEFAULT '',
	updated_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_contacts_lid ON contacts(lid);

CREATE TABLE IF NOT EXISTS group_participants (
	group_jid       TEXT NOT NULL,
	participant_jid TEXT NOT NULL,
	role            TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (group_jid, participant_jid)
);
`,
	},
}

func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS budgie_migrations (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create migrations table: %w", err)
	}

	var current int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM budgie_migrations`).Scan(&current); err != nil {
		return fmt.Errorf("query migration version: %w", err)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO budgie_migrations(version, name, applied_at) VALUES (?, ?, unixepoch())`,
			m.version, m.name,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}
