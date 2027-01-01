package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite"
)

// Store manages the local SQLite database with a single writer connection and a
// concurrent read-only WAL pool, plus small in-memory caches for hot crypto lookups.
type Store struct {
	path     string
	wdb      *sql.DB
	rdb      *sql.DB
	readOnly bool

	mu           sync.RWMutex
	sessionCache map[string][]byte
	senderCache  map[string][]byte
	lidToPN      map[string]string
	pnToLID      map[string]string
	jidToName    map[string]string
	userToName   map[string]string
	ownUsers     map[string]bool
}

// Open initializes (and migrates) a read-write WAL SQLite Store at dbPath.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create db parent dir: %w", err)
	}

	writeDSN := buildDSN(dbPath, false)
	wdb, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open write db: %w", err)
	}
	wdb.SetMaxOpenConns(1)
	wdb.SetMaxIdleConns(1)

	if err := configureWriter(ctx, wdb); err != nil {
		_ = wdb.Close()
		return nil, err
	}
	if err := migrate(ctx, wdb); err != nil {
		_ = wdb.Close()
		return nil, err
	}
	// Tighten DB permissions on disk (best-effort if already exists).
	_ = os.Chmod(dbPath, 0o600)

	readDSN := buildDSN(dbPath, true)
	rdb, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = wdb.Close()
		return nil, fmt.Errorf("open read db: %w", err)
	}
	rdb.SetMaxOpenConns(8)
	rdb.SetMaxIdleConns(4)

	s := &Store{
		path:         dbPath,
		wdb:          wdb,
		rdb:          rdb,
		sessionCache: make(map[string][]byte, 128),
		senderCache:  make(map[string][]byte, 64),
		lidToPN:      make(map[string]string, 128),
		pnToLID:      make(map[string]string, 128),
		jidToName:    make(map[string]string, 256),
		userToName:   make(map[string]string, 256),
		ownUsers:     make(map[string]bool, 4),
	}
	if err := s.preloadLIDMap(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	_ = s.preloadNameCache(ctx)
	return s, nil
}

// OpenReadOnly opens an existing SQLite database strictly in read-only mode for fast CLI queries.
func OpenReadOnly(ctx context.Context, dbPath string) (*Store, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	rdb, err := sql.Open("sqlite", buildDSN(dbPath, true))
	if err != nil {
		return nil, fmt.Errorf("open read-only db: %w", err)
	}
	rdb.SetMaxOpenConns(4)
	rdb.SetMaxIdleConns(2)
	if err := rdb.PingContext(ctx); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("ping read-only db: %w", err)
	}
	s := &Store{
		path:       dbPath,
		rdb:        rdb,
		readOnly:   true,
		lidToPN:    make(map[string]string, 128),
		pnToLID:    make(map[string]string, 128),
		jidToName:  make(map[string]string, 256),
		userToName: make(map[string]string, 256),
		ownUsers:   make(map[string]bool, 4),
	}
	_ = s.preloadLIDMap(ctx)
	_ = s.preloadNameCache(ctx)
	return s, nil
}

func buildDSN(dbPath string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "cache_size(-16000)")
	q.Add("_pragma", "temp_store(MEMORY)")
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
	}
	u := &url.URL{
		Scheme:   "file",
		Path:     dbPath,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func configureWriter(ctx context.Context, db *sql.DB) error {
	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA cache_size = -16000;",
		"PRAGMA temp_store = MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("exec %q: %w", p, err)
		}
	}
	return nil
}

// Close closes both read and write database pools.
func (s *Store) Close() error {
	var firstErr error
	if s.rdb != nil {
		if err := s.rdb.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.wdb != nil {
		if err := s.wdb.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Store) requireWriter() error {
	if s.readOnly || s.wdb == nil {
		return fmt.Errorf("store opened in read-only mode")
	}
	return nil
}

// Path returns the filesystem path of the SQLite database.
func (s *Store) Path() string { return s.path }
