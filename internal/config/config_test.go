package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadWithEnvDefaults(t *testing.T) {
	home := t.TempDir()
	env := Env{
		Getenv:  func(string) string { return "" },
		HomeDir: func() (string, error) { return home, nil },
		UID:     func() int { return 501 },
		GOOS:    "darwin",
	}

	cfg, err := LoadWithEnv(env, Overrides{})
	if err != nil {
		t.Fatalf("LoadWithEnv: %v", err)
	}

	wantDB := filepath.Join(home, ".local", "share", "budgie", "budgie.db")
	if cfg.DBPath != wantDB {
		t.Fatalf("DBPath = %q, want %q", cfg.DBPath, wantDB)
	}
	wantMedia := filepath.Join(home, ".cache", "budgie", "media")
	if cfg.MediaDir != wantMedia {
		t.Fatalf("MediaDir = %q, want %q", cfg.MediaDir, wantMedia)
	}
	wantSock := "/tmp/budgie-501/budgie.sock"
	if cfg.SocketPath != wantSock {
		t.Fatalf("SocketPath = %q, want %q", cfg.SocketPath, wantSock)
	}
	if len(cfg.SocketPath) > MaxSockPathLen {
		t.Fatalf("SocketPath too long: %d", len(cfg.SocketPath))
	}
}

func TestLoadWithEnvXDGOverrides(t *testing.T) {
	base := t.TempDir()
	vars := map[string]string{
		"XDG_DATA_HOME":   filepath.Join(base, "data"),
		"XDG_CACHE_HOME":  filepath.Join(base, "cache"),
		"XDG_RUNTIME_DIR": "/run/user/1000",
	}
	env := Env{
		Getenv:  func(k string) string { return vars[k] },
		HomeDir: func() (string, error) { return "/ignored", nil },
		UID:     func() int { return 1000 },
		GOOS:    "linux",
	}

	cfg, err := LoadWithEnv(env, Overrides{})
	if err != nil {
		t.Fatalf("LoadWithEnv: %v", err)
	}

	if cfg.DBPath != filepath.Join(base, "data", "budgie", "budgie.db") {
		t.Fatalf("unexpected DBPath: %s", cfg.DBPath)
	}
	if cfg.MediaDir != filepath.Join(base, "cache", "budgie", "media") {
		t.Fatalf("unexpected MediaDir: %s", cfg.MediaDir)
	}
	if cfg.SocketPath != "/run/user/1000/budgie.sock" {
		t.Fatalf("unexpected SocketPath: %s", cfg.SocketPath)
	}
}

func TestLoadWithEnvLongSocketFallback(t *testing.T) {
	deep := "/tmp/" + strings.Repeat("a", 110)
	env := Env{
		Getenv: func(k string) string {
			if k == "XDG_RUNTIME_DIR" {
				return deep
			}
			return ""
		},
		HomeDir: func() (string, error) { return t.TempDir(), nil },
		UID:     func() int { return 777 },
	}

	cfg, err := LoadWithEnv(env, Overrides{})
	if err != nil {
		t.Fatalf("LoadWithEnv: %v", err)
	}
	if cfg.SocketPath != "/tmp/budgie-777/budgie.sock" {
		t.Fatalf("expected fallback socket path, got %q", cfg.SocketPath)
	}
}

func TestEnsureDirsPermissions(t *testing.T) {
	base := t.TempDir()
	cfg := Config{
		DataDir:    filepath.Join(base, "data"),
		CacheDir:   filepath.Join(base, "cache"),
		MediaDir:   filepath.Join(base, "cache", "media"),
		RuntimeDir: filepath.Join(base, "run"),
		DBPath:     filepath.Join(base, "data", "budgie.db"),
		SocketPath: filepath.Join(base, "run", "budgie.sock"),
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	for _, dir := range []string{cfg.DataDir, cfg.CacheDir, cfg.MediaDir} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if got := info.Mode().Perm(); got != DirPerm {
			t.Fatalf("dir %s perm = %#o, want %#o", dir, got, DirPerm)
		}
	}
}
