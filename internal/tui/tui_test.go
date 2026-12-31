package tui

import (
	"context"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"budgie/internal/ipc"
	"budgie/internal/store"
)

type mockDS struct {
	mu           sync.Mutex
	chats        []store.Chat
	messages     map[string][]store.Message
	participants map[string][]store.GroupParticipant
	drafts       map[string]string
	sentTexts    []string
	sentReplies  []string
	reactions    []string
	events       chan ipc.Event
}

func newMockDS() *mockDS {
	return &mockDS{
		chats: []store.Chat{
			{JID: "15551111@s.whatsapp.net", Name: "Mom", IsPinned: true, UnreadCount: 1, LastMessageTS: 200},
			{JID: "120363001@g.us", Name: "Engineering", IsGroup: true, LastMessageTS: 150, DraftText: "saved draft"},
		},
		messages: map[string][]store.Message{
			"15551111@s.whatsapp.net": {
				{ID: "M1", ChatJID: "15551111@s.whatsapp.net", SenderJID: "15551111@s.whatsapp.net", Timestamp: 1700000100, TextBody: "Don't forget umbrella"},
			},
			"120363001@g.us": {
				{ID: "G1", ChatJID: "120363001@g.us", SenderJID: "15552222@s.whatsapp.net", Timestamp: 1700000200, TextBody: "Deploy ready", MediaType: "image", MediaSize: 1468006},
			},
		},
		participants: map[string][]store.GroupParticipant{
			"120363001@g.us": {
				{GroupJID: "120363001@g.us", ParticipantJID: "15552222@s.whatsapp.net", DisplayName: "Alice"},
				{GroupJID: "120363001@g.us", ParticipantJID: "15553333@s.whatsapp.net", DisplayName: "Bob"},
			},
		},
		drafts: make(map[string]string),
		events: make(chan ipc.Event, 8),
	}
}

func (d *mockDS) Status(context.Context) (ipc.DaemonStatusResult, error) {
	return ipc.DaemonStatusResult{Running: true, Connected: true, DeviceJID: "me@s.whatsapp.net"}, nil
}
func (d *mockDS) ListChats(context.Context, int) ([]store.Chat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]store.Chat(nil), d.chats...), nil
}
func (d *mockDS) ListMessages(_ context.Context, chatJID string, _ int) ([]store.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]store.Message(nil), d.messages[chatJID]...), nil
}
func (d *mockDS) ListParticipants(_ context.Context, groupJID string) ([]store.GroupParticipant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]store.GroupParticipant(nil), d.participants[groupJID]...), nil
}
func (d *mockDS) SearchMessages(_ context.Context, q string, _ int) ([]store.SearchResult, error) {
	if strings.Contains("umbrella", strings.ToLower(q)) {
		return []store.SearchResult{{MessageID: "M1", ChatJID: "15551111@s.whatsapp.net", ChatName: "Mom", Snippet: "Don't forget [umbrella]"}}, nil
	}
	return nil, nil
}
func (d *mockDS) SaveDraft(_ context.Context, chatJID, draft string) error {
	d.mu.Lock()
	d.drafts[chatJID] = draft
	d.mu.Unlock()
	return nil
}
func (d *mockDS) SendText(_ context.Context, chatJID, text string) (ipc.SendResult, error) {
	d.mu.Lock()
	d.sentTexts = append(d.sentTexts, text)
	d.messages[chatJID] = append(d.messages[chatJID], store.Message{ID: "NEW1", ChatJID: chatJID, TextBody: text, IsFromMe: true, Status: "sent"})
	d.mu.Unlock()
	return ipc.SendResult{MessageID: "NEW1", ChatJID: chatJID}, nil
}
func (d *mockDS) SendReply(_ context.Context, msgID, text string) (ipc.SendResult, error) {
	d.mu.Lock()
	d.sentReplies = append(d.sentReplies, msgID+":"+text)
	d.mu.Unlock()
	return ipc.SendResult{MessageID: "REP1"}, nil
}
func (d *mockDS) SendReaction(_ context.Context, msgID, emoji string) error {
	d.mu.Lock()
	d.reactions = append(d.reactions, msgID+":"+emoji)
	d.mu.Unlock()
	return nil
}
func (d *mockDS) MarkRead(context.Context, string) error { return nil }
func (d *mockDS) DownloadMedia(_ context.Context, msgID string) (ipc.MediaDownloadResult, error) {
	return ipc.MediaDownloadResult{MessageID: msgID, Path: "/tmp/img.jpg"}, nil
}
func (d *mockDS) Subscribe(context.Context) (<-chan ipc.Event, error) { return d.events, nil }

func execCmd(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			execCmd(m, sub)
		}
		return
	}
	if msg != nil {
		_, next := m.Update(msg)
		if next != nil {
			// Avoid blocking forever on event subscription loop.
			if _, isReady := msg.(ipcSubReadyMsg); !isReady {
				execCmd(m, next)
			}
		}
	}
}

func TestTUIAdaptiveLayoutNavigationDraftsMentionsAndOverlays(t *testing.T) {
	ds := newMockDS()
	m := NewModel(context.Background(), ds)
	yanked := ""
	m.copyFn = func(s string) error { yanked = s; return nil }
	m.openFn = func(string) error { return nil }

	// Load initial chats & messages.
	execCmd(m, m.cmdLoadChats())
	execCmd(m, m.cmdLoadStatus())

	// 1. Wide layout renders both sidebar ("Chats") and timeline ("Don't forget umbrella").
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	wideView := m.View()
	if !strings.Contains(wideView, "Chats") || !strings.Contains(wideView, "Don't forget umbrella") {
		t.Fatalf("wide view missing expected panes:\n%s", wideView)
	}

	// 2. Narrow layout (<90 cols) auto-collapses sidebar when focused on timeline.
	m.focus = FocusTimeline
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	narrowView := m.View()
	if strings.Contains(narrowView, "Engineering") {
		t.Fatalf("narrow view should hide sidebar when collapsed:\n%s", narrowView)
	}

	// 3. Yank message ('y') + Reply ('r') + Multi-line composer ('Alt+Enter') + Send ('Enter').
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if yanked != "Don't forget umbrella" {
		t.Fatalf("yanked = %q", yanked)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if m.replyTarget == nil || m.replyTarget.ID != "M1" || m.focus != FocusComposer {
		t.Fatalf("reply key did not activate composer reply banner")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Got it")})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("thanks")})
	_, sendCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	execCmd(m, sendCmd)
	if len(ds.sentReplies) != 1 || ds.sentReplies[0] != "M1:Got it\nthanks" {
		t.Fatalf("sentReplies = %+v", ds.sentReplies)
	}

	// 4. Quick-jump switcher ('/' -> "eng" -> Enter) restores Engineering's saved draft & tests @ mention!
	m.focus = FocusTimeline
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	if m.overlay != OverlayQuickJump {
		t.Fatal("expected OverlayQuickJump")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("eng")})
	_, openCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	execCmd(m, openCmd)
	if m.activeChatJID != "120363001@g.us" || m.composer != "saved draft" {
		t.Fatalf("quick jump failed: active=%q composer=%q", m.activeChatJID, m.composer)
	}

	// Test @ mention autocomplete in group chat.
	m.focus = FocusComposer
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" @al")})
	if !m.mentionActive || len(m.mentionList) != 1 || m.mentionList[0].DisplayName != "Alice" {
		t.Fatalf("expected Alice mention suggestion, got active=%v list=%+v", m.mentionActive, m.mentionList)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if !strings.HasSuffix(m.composer, "@Alice ") {
		t.Fatalf("composer after mention accept = %q", m.composer)
	}

	// 5. Global FTS5 Search overlay (Ctrl+F -> "umbrella" -> Enter jumps back to Mom & M1).
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlF})
	_, searchCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("umbrella")})
	execCmd(m, searchCmd)
	if len(m.searchResults) != 1 {
		t.Fatalf("expected 1 search result, got %d", len(m.searchResults))
	}
	_, jumpCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	execCmd(m, jumpCmd)
	if m.activeChatJID != "15551111@s.whatsapp.net" || m.currentMessage().ID != "M1" {
		t.Fatalf("search jump mismatch: chat=%q msg=%+v", m.activeChatJID, m.currentMessage())
	}

	// 6. Live typing indicator updates header cleanly.
	m.Update(ipcEventMsg{evt: ipc.Event{Type: "typing", ChatJID: "15551111@s.whatsapp.net", State: "composing"}})
	if !strings.Contains(m.View(), "(typing…)") {
		t.Fatal("expected typing indicator in header")
	}
}
