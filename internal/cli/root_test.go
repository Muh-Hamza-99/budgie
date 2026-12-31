package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestOutputNonTTYStripsColor(t *testing.T) {
	var stdout, stderr bytes.Buffer
	out := NewOutput(&stdout, &stderr, false, false)
	if out.Color {
		t.Fatal("expected Color=false for bytes.Buffer (non-TTY)")
	}
	if got := out.Bold("hello"); got != "hello" {
		t.Fatalf("expected plain string, got %q", got)
	}
}

func TestVersionPlainAndJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"--version"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), Version) {
		t.Fatalf("expected version %q in %q", Version, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"--version", "--json"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	var payload map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	if payload["version"] != Version {
		t.Fatalf("json version = %q, want %q", payload["version"], Version)
	}
}

func TestParseGlobalFlags(t *testing.T) {
	gf, rest, err := ParseGlobalFlags([]string{"--db=/tmp/x.db", "chats", "list", "--json", "--limit", "5"})
	if err != nil {
		t.Fatalf("ParseGlobalFlags: %v", err)
	}
	if !gf.JSON || gf.DBPath != "/tmp/x.db" {
		t.Fatalf("unexpected global flags: %+v", gf)
	}
	want := []string{"chats", "list", "--limit", "5"}
	if strings.Join(rest, "|") != strings.Join(want, "|") {
		t.Fatalf("rest = %v, want %v", rest, want)
	}
}

func TestUnknownCommandExitCode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"nope"}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}
