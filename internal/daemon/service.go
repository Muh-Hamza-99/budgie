package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"budgie/internal/config"
	"budgie/internal/ipc"
)

// GenerateLaunchdPlist returns a macOS LaunchAgent plist for `budgie daemon install`.
func GenerateLaunchdPlist(binPath, logPath string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.budgie.daemon</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>daemon</string>
		<string>run</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, binPath, logPath, logPath)
}

// GenerateSystemdUnit returns a Linux systemd --user service unit for `budgie daemon install`.
func GenerateSystemdUnit(binPath string) string {
	return fmt.Sprintf(`[Unit]
Description=Budgie WhatsApp Sync Daemon
After=network-online.target

[Service]
Type=simple
ExecStart=%s daemon run
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, binPath)
}

// InstallUserService writes the OS-appropriate user service file and returns its path.
func InstallUserService(cfg config.Config, binPath string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		dir := filepath.Join(home, "Library", "LaunchAgents")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		p := filepath.Join(dir, "com.budgie.daemon.plist")
		if err := os.WriteFile(p, []byte(GenerateLaunchdPlist(binPath, cfg.LogPath)), 0o644); err != nil {
			return "", err
		}
		return p, nil
	}
	dir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "budgie.service")
	if err := os.WriteFile(p, []byte(GenerateSystemdUnit(binPath)), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// EnsureRunning verifies the daemon is listening on cfg.SocketPath, spawning it in the
// background if needed and waiting briefly until the socket accepts connections.
func EnsureRunning(ctx context.Context, cfg config.Config) error {
	cli := ipc.NewClient(cfg.SocketPath)
	if cli.Ping(ctx) {
		return nil
	}
	if err := SpawnBackground(cfg); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cli.Ping(ctx) {
			return nil
		}
		select {
		case <-time.After(30 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("daemon did not become ready on %s", cfg.SocketPath)
}

// SpawnBackground launches `budgie daemon run` detached in its own session with logs redirected.
func SpawnBackground(cfg config.Config) error {
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate budgie binary: %w", err)
	}
	logFile, err := os.OpenFile(cfg.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log: %w", err)
	}
	defer logFile.Close()

	cmd := exec.Command(exe, "--db", cfg.DBPath, "--socket", cfg.SocketPath, "daemon", "run")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn daemon: %w", err)
	}
	return cmd.Process.Release()
}
