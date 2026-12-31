package tui

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/aymanbagabas/go-osc52/v2"
)

// CopyToClipboard writes text via OSC 52 (works inside tmux/SSH) and falls back to OS clipboard tools.
func CopyToClipboard(text string) error {
	if text == "" {
		return nil
	}
	// Emit OSC 52 sequence to stderr/stdout if TTY.
	seq := osc52.New(text)
	if os.Getenv("TMUX") != "" {
		seq = seq.Tmux()
	}
	_, _ = seq.WriteTo(os.Stderr)

	// Best-effort OS native clipboard command.
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("pbcopy")
	case "linux":
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else if _, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		}
	}
	if cmd != nil {
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	}
	return nil
}
