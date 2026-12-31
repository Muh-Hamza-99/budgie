package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"budgie/internal/config"
	"budgie/internal/daemon"
	"budgie/internal/ipc"
	"budgie/internal/store"
)

func TestCLIEndToEndWithWarmDaemon(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "bg-cli-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)

	cfg := config.Config{
		DataDir:            filepath.Join(base, "data"),
		CacheDir:           filepath.Join(base, "cache"),
		MediaDir:           filepath.Join(base, "cache", "media"),
		RuntimeDir:         base,
		DBPath:             filepath.Join(base, "data", "budgie.db"),
		LogPath:            filepath.Join(base, "data", "budgie.log"),
		SocketPath:         filepath.Join(base, "budgie.sock"),
		PIDPath:            filepath.Join(base, "budgie.pid"),
		MediaRetentionTTL:  24 * time.Hour,
		MediaMaxCacheBytes: 10 << 20,
	}

	fake := daemon.NewFakeBackend("15550000@s.whatsapp.net")
	ctx, cancel := context.WithCancel(context.Background())
	d, err := daemon.New(ctx, daemon.Options{Config: cfg, Backend: fake})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.Start(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	ic := ipc.NewClient(cfg.SocketPath)
	for i := 0; i < 100 && !ic.Ping(ctx); i++ {
		time.Sleep(15 * time.Millisecond)
	}
	if !ic.Ping(ctx) {
		t.Skip("unix socket dial blocked in sandbox; re-run unsandboxed for full E2E")
	}

	_ = d.Store().UpsertChat(ctx, store.Chat{JID: "15551111@s.whatsapp.net", Name: "Mom", UnreadCount: 1, LastMessageTS: time.Now().Unix()})
	_ = d.Store().UpsertMessage(ctx, store.Message{
		ID: "M-1", ChatJID: "15551111@s.whatsapp.net", SenderJID: "15551111@s.whatsapp.net",
		Timestamp: time.Now().Unix(), TextBody: "Pick up groceries please",
	}, false)

	run := func(stdin string, args ...string) (int, string, string) {
		var outBuf, errBuf bytes.Buffer
		full := append([]string{"--db", cfg.DBPath, "--socket", cfg.SocketPath}, args...)
		code := Run(full, strings.NewReader(stdin), &outBuf, &errBuf)
		return code, outBuf.String(), errBuf.String()
	}

	// 1. chats list --json
	code, stdout, stderr := run("", "chats", "list", "--json")
	if code != 0 {
		t.Fatalf("chats list failed (%d): %s", code, stderr)
	}
	var chats []store.Chat
	if err := json.Unmarshal([]byte(stdout), &chats); err != nil || len(chats) != 1 || chats[0].Name != "Mom" {
		t.Fatalf("unexpected chats json: %s (err=%v)", stdout, err)
	}

	// 2. send via stdin pipe
	code, stdout, stderr = run("Done, on my way!\n", "send", "Mom", "--json")
	if code != 0 {
		t.Fatalf("send via stdin failed (%d): %s", code, stderr)
	}
	var sendRes ipc.SendResult
	if err := json.Unmarshal([]byte(stdout), &sendRes); err != nil || sendRes.MessageID == "" {
		t.Fatalf("unexpected send json: %s", stdout)
	}

	// 3. send --file
	attFile := filepath.Join(base, "note.txt")
	_ = os.WriteFile(attFile, []byte("receipt details"), 0o600)
	code, _, stderr = run("", "send", "Mom", "--file", attFile, "--caption", "Receipt")
	if code != 0 {
		t.Fatalf("send --file failed (%d): %s", code, stderr)
	}

	// 4. search via FTS5
	code, stdout, stderr = run("", "search", "groceries", "--json")
	if code != 0 {
		t.Fatalf("search failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "M-1") {
		t.Fatalf("expected M-1 in search results: %s", stdout)
	}

	// 5. reply, react, read
	if code, _, stderr := run("", "reply", "M-1", "Got milk too"); code != 0 {
		t.Fatalf("reply failed: %s", stderr)
	}
	if code, _, stderr := run("", "react", "M-1", "👍"); code != 0 {
		t.Fatalf("react failed: %s", stderr)
	}
	if code, _, stderr := run("", "read", "Mom"); code != 0 {
		t.Fatalf("read failed: %s", stderr)
	}

	// 6. messages list --since 1h
	code, stdout, stderr = run("", "messages", "list", "Mom", "--since", "1h", "--json")
	if code != 0 {
		t.Fatalf("messages list failed (%d): %s", code, stderr)
	}
	var ml ipc.MessagesListResult
	if err := json.Unmarshal([]byte(stdout), &ml); err != nil || len(ml.Messages) < 3 {
		t.Fatalf("expected >=3 messages, got %+v (err=%v)", ml, err)
	}
}
