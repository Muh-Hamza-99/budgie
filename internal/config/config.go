package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

const (
	AppName        = "budgie"
	DirPerm        = 0o700
	FilePerm       = 0o600
	DefaultTTL     = 7 * 24 * time.Hour
	DefaultMaxMB   = 256
	DefaultMinJit  = 300 * time.Millisecond
	DefaultMaxJit  = 900 * time.Millisecond
	MaxSockPathLen = 100 // Safe margin under macOS 104-byte sockaddr_un.sun_path limit.
)

// Config holds resolved filesystem paths and runtime behavior for Budgie.
type Config struct {
	DataDir              string
	CacheDir             string
	RuntimeDir           string
	DBPath               string
	MediaDir             string
	LogPath              string
	SocketPath           string
	PIDPath              string
	MediaRetentionTTL    time.Duration
	MediaMaxCacheBytes   int64
	SendMinJitter        time.Duration
	SendMaxJitter        time.Duration
	NotificationsEnabled bool
}

// Overrides allows CLI flags or tests to override resolved config values.
type Overrides struct {
	DBPath     string
	SocketPath string
	DataDir    string
	CacheDir   string
	RuntimeDir string
}

// Env abstracts environment lookups for deterministic testing.
type Env struct {
	Getenv  func(string) string
	HomeDir func() (string, error)
	UID     func() int
	GOOS    string
}

func defaultEnv() Env {
	return Env{
		Getenv:  os.Getenv,
		HomeDir: os.UserHomeDir,
		UID:     os.Getuid,
		GOOS:    runtime.GOOS,
	}
}

// Load resolves Config from standard OS/XDG environment variables and optional overrides.
func Load(ov Overrides) (Config, error) {
	return LoadWithEnv(defaultEnv(), ov)
}

// LoadWithEnv resolves Config using the provided environment hooks.
func LoadWithEnv(env Env, ov Overrides) (Config, error) {
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	if env.HomeDir == nil {
		env.HomeDir = os.UserHomeDir
	}
	if env.UID == nil {
		env.UID = os.Getuid
	}
	if env.GOOS == "" {
		env.GOOS = runtime.GOOS
	}

	home, err := env.HomeDir()
	if err != nil {
		return Config{}, fmt.Errorf("resolve home directory: %w", err)
	}

	dataDir := ov.DataDir
	if dataDir == "" {
		if xdgData := env.Getenv("XDG_DATA_HOME"); xdgData != "" {
			dataDir = filepath.Join(xdgData, AppName)
		} else {
			dataDir = filepath.Join(home, ".local", "share", AppName)
		}
	}

	cacheDir := ov.CacheDir
	if cacheDir == "" {
		if xdgCache := env.Getenv("XDG_CACHE_HOME"); xdgCache != "" {
			cacheDir = filepath.Join(xdgCache, AppName)
		} else {
			cacheDir = filepath.Join(home, ".cache", AppName)
		}
	}

	runtimeDir := ov.RuntimeDir
	if runtimeDir == "" {
		if xdgRuntime := env.Getenv("XDG_RUNTIME_DIR"); xdgRuntime != "" {
			runtimeDir = xdgRuntime
		} else {
			// Keep Unix socket path short (<104 bytes on macOS) and user-scoped.
			runtimeDir = filepath.Join("/tmp", AppName+"-"+strconv.Itoa(env.UID()))
		}
	}

	dbPath := ov.DBPath
	if dbPath == "" {
		dbPath = filepath.Join(dataDir, AppName+".db")
	}

	sockPath := ov.SocketPath
	if sockPath == "" {
		sockPath = filepath.Join(runtimeDir, AppName+".sock")
	}
	if len(sockPath) > MaxSockPathLen {
		// Fall back to short UID-scoped /tmp path if custom XDG_RUNTIME_DIR is too deep.
		runtimeDir = filepath.Join("/tmp", AppName+"-"+strconv.Itoa(env.UID()))
		sockPath = filepath.Join(runtimeDir, AppName+".sock")
	}

	return Config{
		DataDir:              dataDir,
		CacheDir:             cacheDir,
		RuntimeDir:           runtimeDir,
		DBPath:               dbPath,
		MediaDir:             filepath.Join(cacheDir, "media"),
		LogPath:              filepath.Join(dataDir, AppName+".log"),
		SocketPath:           sockPath,
		PIDPath:              filepath.Join(runtimeDir, AppName+".pid"),
		MediaRetentionTTL:    DefaultTTL,
		MediaMaxCacheBytes:   DefaultMaxMB << 20,
		SendMinJitter:        DefaultMinJit,
		SendMaxJitter:        DefaultMaxJit,
		NotificationsEnabled: true,
	}, nil
}

// EnsureDirs creates all required Budgie directories with strict 0700 permissions.
func (c Config) EnsureDirs() error {
	dirs := []string{
		c.DataDir,
		c.CacheDir,
		c.MediaDir,
		c.RuntimeDir,
		filepath.Dir(c.DBPath),
		filepath.Dir(c.SocketPath),
	}
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		if dir == "" || dir == "." {
			continue
		}
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		if err := os.MkdirAll(dir, DirPerm); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
		// Only tighten permissions on directories owned by Budgie (not shared XDG_RUNTIME_DIR).
		if dir == c.DataDir || dir == c.CacheDir || dir == c.MediaDir || filepath.Base(dir) == AppName+"-"+strconv.Itoa(os.Getuid()) {
			if err := os.Chmod(dir, DirPerm); err != nil {
				return fmt.Errorf("chmod dir %s: %w", dir, err)
			}
		}
	}
	return nil
}
