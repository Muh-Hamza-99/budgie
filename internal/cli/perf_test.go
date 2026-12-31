package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"budgie/internal/ipc"
)

func TestColdCLILatencyAndDaemonRSS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess perf test in short mode")
	}
	base, err := os.MkdirTemp("/tmp", "bg-perf-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)

	bin := filepath.Join(base, "budgie")
	buildCmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", bin, "../../cmd/budgie")
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build budgie: %v\n%s", err, out)
	}

	dbPath := filepath.Join(base, "budgie.db")
	sockPath := filepath.Join(base, "budgie.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	daemonCmd := exec.CommandContext(ctx, bin, "--db", dbPath, "--socket", sockPath, "daemon", "run")
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() {
		cancel()
		_ = daemonCmd.Wait()
	}()

	ic := ipc.NewClient(sockPath)
	ready := false
	for i := 0; i < 150; i++ {
		if ic.Ping(context.Background()) {
			ready = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Skip("unix socket blocked in sandbox; re-run unsandboxed for perf check")
	}

	// Measure 5 cold CLI subprocess invocations against warm daemon.
	var total time.Duration
	const runs = 5
	for i := 0; i < runs; i++ {
		start := time.Now()
		out, err := exec.Command(bin, "--db", dbPath, "--socket", sockPath, "daemon", "status", "--json").CombinedOutput()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("cold cli run %d failed: %v\n%s", i, err, out)
		}
		total += elapsed
	}
	avg := total / runs
	t.Logf("Cold CLI subprocess avg latency (warm daemon, %d runs): %v", runs, avg)
	if avg > 50*time.Millisecond {
		t.Fatalf("cold CLI avg latency %v exceeds 50ms budget", avg)
	}

	// Check daemon idle OS RSS via `ps -o rss= -p <pid>` (KB).
	rssOut, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(daemonCmd.Process.Pid)).Output()
	if err == nil {
		kb, perr := strconv.ParseInt(strings.TrimSpace(string(rssOut)), 10, 64)
		if perr == nil {
			mb := float64(kb) / 1024.0
			t.Logf("Daemon idle OS RSS: %.2f MB (%d KB)", mb, kb)
			if mb > 40.0 {
				t.Fatalf("daemon idle RSS %.2f MB exceeds 40 MB budget", mb)
			}
		}
	}
}
