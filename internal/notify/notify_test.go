package notify

import (
	"testing"
	"time"
)

func TestNotifierBurstThrottle(t *testing.T) {
	n := New(50 * time.Millisecond)
	calls := 0
	n.dispatch = func(title, body string) error {
		calls++
		return nil
	}

	if !n.Notify("chat1", "Mom", "msg 1") {
		t.Fatal("first notification should send")
	}
	if n.Notify("chat1", "Mom", "msg 2") {
		t.Fatal("immediate burst notification for same chat should be throttled")
	}
	if !n.Notify("chat2", "Bob", "msg 1") {
		t.Fatal("notification for different chat should not be throttled")
	}
	time.Sleep(60 * time.Millisecond)
	if !n.Notify("chat1", "Mom", "msg 3") {
		t.Fatal("notification after minInterval should send")
	}
	if calls != 3 {
		t.Fatalf("dispatch calls = %d, want 3", calls)
	}
}
