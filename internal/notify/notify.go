package notify

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Notifier dispatches burst-throttled native desktop notifications on macOS and Linux.
type Notifier struct {
	minInterval time.Duration
	dispatch    func(title, body string) error

	mu      sync.Mutex
	lastPer map[string]time.Time
}

func New(minInterval time.Duration) *Notifier {
	if minInterval <= 0 {
		minInterval = 3 * time.Second
	}
	return &Notifier{
		minInterval: minInterval,
		dispatch:    osDispatch,
		lastPer:     make(map[string]time.Time),
	}
}

// Notify sends a desktop notification for key (e.g. chatJID), dropping burst duplicates within minInterval.
func (n *Notifier) Notify(key, title, body string) bool {
	n.mu.Lock()
	now := time.Now()
	if prev, ok := n.lastPer[key]; ok && now.Sub(prev) < n.minInterval {
		n.mu.Unlock()
		return false
	}
	n.lastPer[key] = now
	n.mu.Unlock()

	if len(body) > 160 {
		body = body[:157] + "..."
	}
	_ = n.dispatch(title, body)
	return true
}

func osDispatch(title, body string) error {
	switch runtime.GOOS {
	case "darwin":
		script := fmt.Sprintf(`display notification %q with title %q`, sanitizeAppleScript(body), sanitizeAppleScript(title))
		return exec.Command("osascript", "-e", script).Start()
	case "linux":
		return exec.Command("notify-send", "--app-name=Budgie", title, body).Start()
	default:
		return nil
	}
}

func sanitizeAppleScript(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}
