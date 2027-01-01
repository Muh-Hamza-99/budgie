package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// SaveDevice persists the singleton local WhatsApp device record.
func (s *Store) SaveDevice(ctx context.Context, d DeviceRecord) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `
		INSERT INTO wa_device (
			id, jid, lid, registration_id,
			noise_priv, noise_pub, identity_priv, identity_pub,
			signed_prekey_id, signed_prekey_priv, signed_prekey_pub, signed_prekey_sig,
			adv_secret, adv_details, adv_account_sig, adv_account_sig_key, adv_device_sig,
			push_name, platform, routing_info
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			jid = excluded.jid,
			lid = excluded.lid,
			registration_id = excluded.registration_id,
			noise_priv = excluded.noise_priv,
			noise_pub = excluded.noise_pub,
			identity_priv = excluded.identity_priv,
			identity_pub = excluded.identity_pub,
			signed_prekey_id = excluded.signed_prekey_id,
			signed_prekey_priv = excluded.signed_prekey_priv,
			signed_prekey_pub = excluded.signed_prekey_pub,
			signed_prekey_sig = excluded.signed_prekey_sig,
			adv_secret = excluded.adv_secret,
			adv_details = excluded.adv_details,
			adv_account_sig = excluded.adv_account_sig,
			adv_account_sig_key = excluded.adv_account_sig_key,
			adv_device_sig = excluded.adv_device_sig,
			push_name = excluded.push_name,
			platform = excluded.platform,
			routing_info = excluded.routing_info
	`,
		d.JID, d.LID, d.RegistrationID,
		d.NoisePriv, d.NoisePub, d.IdentityPriv, d.IdentityPub,
		d.SignedPreKeyID, d.SignedPreKeyPriv, d.SignedPreKeyPub, d.SignedPreKeySig,
		d.ADVSecret, d.ADVDetails, d.ADVAccountSig, d.ADVAccountSigKey, d.ADVDeviceSig,
		d.PushName, d.Platform, d.RoutingInfo,
	)
	if err == nil {
		s.recordOwnDeviceLocked(d.JID, d.LID)
	}
	return err
}

// LoadDevice loads the local device identity record, returning ErrNotFound if unpaired.
func (s *Store) LoadDevice(ctx context.Context) (DeviceRecord, error) {
	var d DeviceRecord
	err := s.rdb.QueryRowContext(ctx, `
		SELECT jid, lid, registration_id,
		       noise_priv, noise_pub, identity_priv, identity_pub,
		       signed_prekey_id, signed_prekey_priv, signed_prekey_pub, signed_prekey_sig,
		       adv_secret, adv_details, adv_account_sig, adv_account_sig_key, adv_device_sig,
		       push_name, platform, routing_info
		FROM wa_device WHERE id = 1
	`).Scan(
		&d.JID, &d.LID, &d.RegistrationID,
		&d.NoisePriv, &d.NoisePub, &d.IdentityPriv, &d.IdentityPub,
		&d.SignedPreKeyID, &d.SignedPreKeyPriv, &d.SignedPreKeyPub, &d.SignedPreKeySig,
		&d.ADVSecret, &d.ADVDetails, &d.ADVAccountSig, &d.ADVAccountSigKey, &d.ADVDeviceSig,
		&d.PushName, &d.Platform, &d.RoutingInfo,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceRecord{}, ErrNotFound
	}
	return d, err
}

// ClearDevice removes all protocol credentials (used on logout).
func (s *Store) ClearDevice(ctx context.Context) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	tables := []string{
		"wa_device", "wa_identities", "wa_prekeys", "wa_sessions",
		"wa_sender_keys", "wa_app_state_keys", "wa_app_state_versions",
		"wa_app_state_macs", "wa_device_list_cache",
	}
	for _, tbl := range tables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	clear(s.sessionCache)
	clear(s.senderCache)
	s.mu.Unlock()
	return nil
}

// PutIdentity stores or updates a remote Signal identity public key.
func (s *Store) PutIdentity(ctx context.Context, addr string, pubKey []byte) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx,
		`INSERT INTO wa_identities (address, identity_key) VALUES (?, ?)
		 ON CONFLICT(address) DO UPDATE SET identity_key = excluded.identity_key`,
		addr, pubKey,
	)
	return err
}

// GetIdentity returns the stored remote identity key, or nil if unknown (TOFU).
func (s *Store) GetIdentity(ctx context.Context, addr string) ([]byte, error) {
	var key []byte
	err := s.rdb.QueryRowContext(ctx, `SELECT identity_key FROM wa_identities WHERE address = ?`, addr).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return key, err
}

// PutPreKeys inserts a batch of newly generated one-time prekeys in a single transaction.
func (s *Store) PutPreKeys(ctx context.Context, keys []PreKeyRecord) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO wa_prekeys (key_id, priv, pub, uploaded) VALUES (?, ?, ?, ?)`,
			k.KeyID, k.Priv, k.Pub, boolToInt(k.Uploaded),
		); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// GetPreKey loads a one-time prekey by ID.
func (s *Store) GetPreKey(ctx context.Context, id uint32) (PreKeyRecord, error) {
	var r PreKeyRecord
	var up int
	err := s.rdb.QueryRowContext(ctx, `SELECT key_id, priv, pub, uploaded FROM wa_prekeys WHERE key_id = ?`, id).
		Scan(&r.KeyID, &r.Priv, &r.Pub, &up)
	if errors.Is(err, sql.ErrNoRows) {
		return PreKeyRecord{}, ErrNotFound
	}
	r.Uploaded = up == 1
	return r, err
}

// DeletePreKey removes a consumed one-time prekey.
func (s *Store) DeletePreKey(ctx context.Context, id uint32) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `DELETE FROM wa_prekeys WHERE key_id = ?`, id)
	return err
}

// NextPreKeyID returns the next unused prekey ID (starting at 1).
func (s *Store) NextPreKeyID(ctx context.Context) (uint32, error) {
	var maxID uint32
	if err := s.rdb.QueryRowContext(ctx, `SELECT COALESCE(MAX(key_id), 0) FROM wa_prekeys`).Scan(&maxID); err != nil {
		return 0, err
	}
	return maxID + 1, nil
}

// CountUploadedPreKeys returns how many uploaded prekeys remain locally.
func (s *Store) CountUploadedPreKeys(ctx context.Context) (int, error) {
	var n int
	err := s.rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM wa_prekeys WHERE uploaded = 1`).Scan(&n)
	return n, err
}

// PutSession persists a serialized Signal Double Ratchet session (write-through cache).
func (s *Store) PutSession(ctx context.Context, addr string, record []byte) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx,
		`INSERT INTO wa_sessions (address, record, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(address) DO UPDATE SET record = excluded.record, updated_at = excluded.updated_at`,
		addr, record, time.Now().Unix(),
	)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if len(s.sessionCache) > 2048 {
		clear(s.sessionCache)
	}
	s.sessionCache[addr] = bytes.Clone(record)
	s.mu.Unlock()
	return nil
}

// GetSession retrieves a serialized Signal session from cache or SQLite.
func (s *Store) GetSession(ctx context.Context, addr string) ([]byte, error) {
	s.mu.RLock()
	if cached, ok := s.sessionCache[addr]; ok {
		s.mu.RUnlock()
		return bytes.Clone(cached), nil
	}
	s.mu.RUnlock()

	var rec []byte
	err := s.rdb.QueryRowContext(ctx, `SELECT record FROM wa_sessions WHERE address = ?`, addr).Scan(&rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.sessionCache[addr] = bytes.Clone(rec)
	s.mu.Unlock()
	return rec, nil
}

// DeleteSession removes a Signal session.
func (s *Store) DeleteSession(ctx context.Context, addr string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx, `DELETE FROM wa_sessions WHERE address = ?`, addr)
	if err == nil {
		s.mu.Lock()
		delete(s.sessionCache, addr)
		s.mu.Unlock()
	}
	return err
}

// PutSenderKey stores a serialized Group Sender Key record (write-through cache).
func (s *Store) PutSenderKey(ctx context.Context, groupJID, senderID string, record []byte) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx,
		`INSERT INTO wa_sender_keys (group_jid, sender_id, record, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(group_jid, sender_id) DO UPDATE SET record = excluded.record, updated_at = excluded.updated_at`,
		groupJID, senderID, record, time.Now().Unix(),
	)
	if err != nil {
		return err
	}
	key := groupJID + "|" + senderID
	s.mu.Lock()
	if len(s.senderCache) > 1024 {
		clear(s.senderCache)
	}
	s.senderCache[key] = bytes.Clone(record)
	s.mu.Unlock()
	return nil
}

// GetSenderKey fetches a Group Sender Key record from cache or SQLite.
func (s *Store) GetSenderKey(ctx context.Context, groupJID, senderID string) ([]byte, error) {
	key := groupJID + "|" + senderID
	s.mu.RLock()
	if cached, ok := s.senderCache[key]; ok {
		s.mu.RUnlock()
		return bytes.Clone(cached), nil
	}
	s.mu.RUnlock()

	var rec []byte
	err := s.rdb.QueryRowContext(ctx,
		`SELECT record FROM wa_sender_keys WHERE group_jid = ? AND sender_id = ?`,
		groupJID, senderID,
	).Scan(&rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.senderCache[key] = bytes.Clone(rec)
	s.mu.Unlock()
	return rec, nil
}

func normalizeLIDPN(lid, pn string) (string, string) {
	if strings.HasSuffix(lid, "@s.whatsapp.net") && strings.HasSuffix(pn, "@lid") {
		return pn, lid
	}
	return lid, pn
}

// PutLIDMapping stores a canonical LID <-> Phone-Number JID mapping.
func (s *Store) PutLIDMapping(ctx context.Context, lid, pn string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	if lid == "" || pn == "" {
		return nil
	}
	lid, pn = normalizeLIDPN(lid, pn)
	_, err := s.wdb.ExecContext(ctx,
		`INSERT INTO wa_lid_map (lid, pn) VALUES (?, ?)
		 ON CONFLICT(lid) DO UPDATE SET pn = excluded.pn`,
		lid, pn,
	)
	if err == nil {
		s.mu.Lock()
		s.lidToPN[lid] = pn
		s.pnToLID[pn] = lid
		s.mu.Unlock()
	}
	return err
}

// ResolvePNFromLID returns the mapped phone-number JID for a LID, if known.
func (s *Store) ResolvePNFromLID(lid string) (string, bool) {
	s.mu.RLock()
	pn, ok := s.lidToPN[lid]
	s.mu.RUnlock()
	return pn, ok
}

// ResolveLIDFromPN returns the mapped LID for a phone-number JID, if known.
func (s *Store) ResolveLIDFromPN(pn string) (string, bool) {
	s.mu.RLock()
	lid, ok := s.pnToLID[pn]
	s.mu.RUnlock()
	return lid, ok
}

func (s *Store) preloadLIDMap(ctx context.Context) error {
	rows, err := s.rdb.QueryContext(ctx, `SELECT lid, pn FROM wa_lid_map`)
	if err != nil {
		return err
	}
	defer rows.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for rows.Next() {
		var lid, pn string
		if err := rows.Scan(&lid, &pn); err != nil {
			return err
		}
		lid, pn = normalizeLIDPN(lid, pn)
		s.lidToPN[lid] = pn
		s.pnToLID[pn] = lid
	}
	return rows.Err()
}

// PutAppStateKey stores a WhatsApp App State sync key.
func (s *Store) PutAppStateKey(ctx context.Context, k AppStateKeyRecord) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx,
		`INSERT INTO wa_app_state_keys (key_id, key_data, timestamp, fingerprint) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key_id) DO UPDATE SET key_data = excluded.key_data, timestamp = excluded.timestamp, fingerprint = excluded.fingerprint`,
		k.KeyID, k.KeyData, k.Timestamp, k.Fingerprint,
	)
	return err
}

// GetAppStateKey loads an App State sync key by ID.
func (s *Store) GetAppStateKey(ctx context.Context, keyID []byte) (AppStateKeyRecord, error) {
	var k AppStateKeyRecord
	err := s.rdb.QueryRowContext(ctx,
		`SELECT key_id, key_data, timestamp, fingerprint FROM wa_app_state_keys WHERE key_id = ?`, keyID,
	).Scan(&k.KeyID, &k.KeyData, &k.Timestamp, &k.Fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return AppStateKeyRecord{}, ErrNotFound
	}
	return k, err
}

// PutAppStateVersion saves the version and 128-byte LTHash for an App State collection.
func (s *Store) PutAppStateVersion(ctx context.Context, v AppStateVersion) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	_, err := s.wdb.ExecContext(ctx,
		`INSERT INTO wa_app_state_versions (name, version, hash) VALUES (?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET version = excluded.version, hash = excluded.hash`,
		v.Name, v.Version, v.Hash,
	)
	return err
}

// GetAppStateVersion returns the current version and 128-byte LTHash (zero-initialized if absent).
func (s *Store) GetAppStateVersion(ctx context.Context, name string) (AppStateVersion, error) {
	var v AppStateVersion
	err := s.rdb.QueryRowContext(ctx,
		`SELECT name, version, hash FROM wa_app_state_versions WHERE name = ?`, name,
	).Scan(&v.Name, &v.Version, &v.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		return AppStateVersion{Name: name, Version: 0, Hash: make([]byte, 128)}, nil
	}
	return v, err
}

// PutDeviceListCache caches the usync device list for a user JID.
func (s *Store) PutDeviceListCache(ctx context.Context, userJID string, devices []string, dhash string) error {
	if err := s.requireWriter(); err != nil {
		return err
	}
	raw, err := json.Marshal(devices)
	if err != nil {
		return err
	}
	_, err = s.wdb.ExecContext(ctx,
		`INSERT INTO wa_device_list_cache (user_jid, devices_json, dhash, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_jid) DO UPDATE SET devices_json = excluded.devices_json, dhash = excluded.dhash, updated_at = excluded.updated_at`,
		userJID, string(raw), dhash, time.Now().Unix(),
	)
	return err
}

// GetDeviceListCache returns cached device JIDs if present.
func (s *Store) GetDeviceListCache(ctx context.Context, userJID string) ([]string, string, int64, error) {
	var raw, dhash string
	var ts int64
	err := s.rdb.QueryRowContext(ctx,
		`SELECT devices_json, dhash, updated_at FROM wa_device_list_cache WHERE user_jid = ?`, userJID,
	).Scan(&raw, &dhash, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", 0, ErrNotFound
	}
	if err != nil {
		return nil, "", 0, err
	}
	var devices []string
	if err := json.Unmarshal([]byte(raw), &devices); err != nil {
		return nil, "", 0, err
	}
	return devices, dhash, ts, nil
}
