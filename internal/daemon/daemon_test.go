package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"budgie/internal/config"
	"budgie/internal/ipc"
	"budgie/internal/store"
	waClient "budgie/internal/wa/client"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
)

func startTestDaemon(t *testing.T) (*Daemon, *FakeBackend, *ipc.Client, config.Config) {
	t.Helper()
	// Keep temp dir short for Unix socket path length on macOS.
	base, err := os.MkdirTemp("/tmp", "bg-d-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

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
		SendMinJitter:      0,
		SendMaxJitter:      0,
	}

	fake := NewFakeBackend("15550000@s.whatsapp.net")
	ctx, cancel := context.WithCancel(context.Background())
	d, err := New(ctx, Options{Config: cfg, Backend: fake})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- d.Start(ctx) }()

	cli := ipc.NewClient(cfg.SocketPath)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cli.Ping(context.Background()) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !cli.Ping(context.Background()) {
		select {
		case err := <-done:
			t.Fatalf("daemon exited early: %v", err)
		default:
			t.Fatal("daemon failed to start listening")
		}
	}

	t.Cleanup(func() {
		cancel()
		<-done
	})
	return d, fake, cli, cfg
}

func TestDaemonNDJSONSocketPermsRPCAndStreaming(t *testing.T) {
	d, fake, cli, cfg := startTestDaemon(t)
	ctx := context.Background()

	// 1. Verify Unix socket has strict 0600 permissions.
	info, err := os.Stat(cfg.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket perm = %#o, want 0600", got)
	}

	// 2. Seed a chat and check cold NDJSON RPC latency.
	_ = d.Store().UpsertChat(ctx, store.Chat{JID: "15551111@s.whatsapp.net", Name: "Mom"})

	start := time.Now()
	var stRes ipc.DaemonStatusResult
	if err := cli.Call(ctx, ipc.MethodDaemonStatus, nil, &stRes); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	elapsed := time.Since(start)
	if !stRes.Running || !stRes.Connected || stRes.DeviceJID != "15550000@s.whatsapp.net" {
		t.Fatalf("unexpected status: %+v", stRes)
	}
	if elapsed > 20*time.Millisecond {
		t.Fatalf("NDJSON RPC took %v, want <20ms", elapsed)
	}

	// 3. Subscribe to live events stream and emit an incoming message from backend.
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	gotEvt := make(chan ipc.Event, 4)
	go func() {
		_ = cli.Stream(subCtx, ipc.MethodEventsSubscribe, ipc.SubscribeParams{}, func(e ipc.Event) error {
			gotEvt <- e
			return nil
		})
	}()
	time.Sleep(30 * time.Millisecond)

	fromJID, _ := types.ParseJID("15551111@s.whatsapp.net")
	fake.Emit(waClient.EventMessage{
		ID:        "IN-1",
		ChatJID:   fromJID,
		SenderJID: fromJID,
		Timestamp: time.Now().Unix(),
		PushName:  "Mom",
		Message:   &wire.Message{Conversation: "Dinner at 7?"},
	})

	select {
	case evt := <-gotEvt:
		if evt.Type != "message" || evt.Message == nil || evt.Message.TextBody != "Dinner at 7?" {
			t.Fatalf("unexpected streamed event: %+v", evt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for streamed event")
	}

	// 4. Send reply, react, search, and mark read via IPC.
	var sendRes ipc.SendResult
	if err := cli.Call(ctx, ipc.MethodReply, ipc.ReplyParams{MessageID: "IN-1", Text: "On my way!"}, &sendRes); err != nil {
		t.Fatalf("reply: %v", err)
	}
	if err := cli.Call(ctx, ipc.MethodReact, ipc.ReactParams{MessageID: "IN-1", Emoji: "❤️"}, &sendRes); err != nil {
		t.Fatalf("react: %v", err)
	}
	var hits []store.SearchResult
	if err := cli.Call(ctx, ipc.MethodSearch, ipc.SearchParams{Query: "Dinner"}, &hits); err != nil || len(hits) != 1 {
		t.Fatalf("search = %+v, err=%v", hits, err)
	}
	var readResp map[string]any
	if err := cli.Call(ctx, ipc.MethodRead, ipc.ReadParams{ChatQuery: "Mom"}, &readResp); err != nil {
		t.Fatalf("read: %v", err)
	}
	c, _ := d.Store().GetChat(ctx, "15551111@s.whatsapp.net")
	if c.UnreadCount != 0 {
		t.Fatalf("unread count after read = %d, want 0", c.UnreadCount)
	}
}

func TestPruneMediaCacheTTLAndSize(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	oldFile := filepath.Join(dir, "old.jpg")
	newFile := filepath.Join(dir, "new.jpg")
	_ = os.WriteFile(oldFile, make([]byte, 100), 0o600)
	_ = os.WriteFile(newFile, make([]byte, 100), 0o600)
	_ = os.Chtimes(oldFile, now.Add(-48*time.Hour), now.Add(-48*time.Hour))

	removed, err := PruneMediaCache(dir, 24*time.Hour, 1024, now)
	if err != nil || removed != 1 {
		t.Fatalf("PruneMediaCache = (%d, %v), want (1, nil)", removed, err)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("expected old file removed")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatal("expected new file retained")
	}
}

func TestAuthLoginSingleQRAtATimeAndReLoginNoStall(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "bg-qr-*")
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

	fake := NewFakeBackend("") // unpaired
	ctx, cancel := context.WithCancel(context.Background())
	d, err := New(ctx, Options{Config: cfg, Backend: fake})
	if err != nil {
		t.Fatal(err)
	}
	d.qrFirstTimeout = 150 * time.Millisecond
	d.qrNextTimeout = 150 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- d.Start(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	cli := ipc.NewClient(cfg.SocketPath)
	for i := 0; i < 100 && !cli.Ping(context.Background()); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !cli.Ping(context.Background()) {
		t.Fatal("daemon failed to start")
	}

	// Run #1: must emit ONLY 1 QR immediately (not all 3 at once), then cancel cleanly.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Second)
	var got1 []string
	go func() {
		time.Sleep(60 * time.Millisecond)
		cancel1()
	}()
	_ = cli.Stream(ctx1, ipc.MethodAuthLogin, nil, func(e ipc.Event) error {
		if e.Type == "qr" {
			got1 = append(got1, e.QRCode)
		}
		return nil
	})
	if len(got1) != 1 || got1[0] != "FAKE-QR-1,NOISE,IDENT,ADV" {
		t.Fatalf("run #1 expected exactly 1 QR immediately, got %v", got1)
	}

	// Run #2 right after cancel: must NOT stall and must immediately receive a fresh QR!
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	var got2 []string
	_ = cli.Stream(ctx2, ipc.MethodAuthLogin, nil, func(e ipc.Event) error {
		if e.Type == "qr" {
			got2 = append(got2, e.QRCode)
			if len(got2) == 2 {
				// Confirm timer rotates to QR #2 cleanly.
				cancel2()
			}
		}
		return nil
	})
	if len(got2) != 2 || got2[0] != "FAKE-QR-1,NOISE,IDENT,ADV" || got2[1] != "FAKE-QR-2,NOISE,IDENT,ADV" {
		t.Fatalf("run #2 expected QR-1 then rotated QR-2 without stalling, got %v", got2)
	}
}

func TestGenerateLaunchdPlistValid(t *testing.T) {
	plist := GenerateLaunchdPlist("/usr/local/bin/budgie", "/tmp/budgie.log")
	if runtime.GOOS == "darwin" {
		p := filepath.Join(t.TempDir(), "test.plist")
		_ = os.WriteFile(p, []byte(plist), 0o600)
		if out, err := exec.Command("plutil", "-lint", p).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint failed: %v: %s", err, out)
		}
	}
}
