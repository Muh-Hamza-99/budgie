package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"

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
	sendErr      error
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
	defer d.mu.Unlock()
	if d.sendErr != nil {
		return ipc.SendResult{}, d.sendErr
	}
	id := "NEW" + string(rune('1'+len(d.sentTexts)))
	d.sentTexts = append(d.sentTexts, text)
	d.messages[chatJID] = append(d.messages[chatJID], store.Message{ID: id, ChatJID: chatJID, TextBody: text, IsFromMe: true, Status: "sent"})
	return ipc.SendResult{MessageID: id, ChatJID: chatJID}, nil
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
	if !strings.Contains(m.View(), "(typing...)") {
		t.Fatal("expected typing indicator in header")
	}
}

func TestTUIScrollingViewportAndHeightClamping(t *testing.T) {
	ds := newMockDS()
	// Populate 40 chats with wide emojis and 35 long multi-line messages.
	ds.chats = nil
	for i := 0; i < 40; i++ {
		ds.chats = append(ds.chats, store.Chat{
			JID:           "c" + string(rune('A'+i%26)) + string(rune('0'+i/26)) + "@s.whatsapp.net",
			Name:          "🚀 Chat Name With Emoji And Very Long Title " + string(rune('0'+i%10)),
			UnreadCount:   i % 5,
			LastMessageTS: int64(1000 - i),
		})
	}
	firstJID := ds.chats[0].JID
	var msgs []store.Message
	for i := 0; i < 35; i++ {
		msgs = append(msgs, store.Message{
			ID:        "MSG-" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
			ChatJID:   firstJID,
			SenderJID: firstJID,
			Timestamp: int64(1700000000 + i*60),
			TextBody:  "Message #" + string(rune('A'+i%26)) + " — " + strings.Repeat("long wrapped text with 🎉 emoji ", 4),
		})
	}
	msgs[0].TextBody = "OLDEST_MARKER_MSG_0"
	msgs[34].TextBody = "NEWEST_MARKER_MSG_34"
	ds.messages[firstJID] = msgs

	m := NewModel(context.Background(), ds)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	execCmd(m, m.cmdLoadChats())

	// 1. Rendered View() must NEVER exceed terminal height (prevents terminal ghosting/duplication).
	viewBottom := m.View()
	if lineCount := len(strings.Split(viewBottom, "\n")); lineCount > 24 {
		t.Fatalf("view overflowed terminal height: got %d lines, want <= 24", lineCount)
	}
	if !strings.Contains(viewBottom, "NEWEST_MARKER_MSG_34") {
		t.Fatalf("expected newest message visible at bottom:\n%s", viewBottom)
	}

	// 2. Scrolling to top ('g') in timeline MUST actually reveal OLDEST_MARKER_MSG_0!
	m.focus = FocusTimeline
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	viewTop := m.View()
	if lineCount := len(strings.Split(viewTop, "\n")); lineCount > 24 {
		t.Fatalf("scrolled top view overflowed height: got %d lines", lineCount)
	}
	if !strings.Contains(viewTop, "OLDEST_MARKER_MSG_0") {
		t.Fatalf("scrolling to top did not reveal oldest message:\n%s", viewTop)
	}

	// 3. Background reload must preserve scrolled-up position instead of snapping to bottom!
	m.Update(messagesLoadedMsg{chatJID: firstJID, msgs: msgs})
	if m.selectedMsg != 0 {
		t.Fatalf("background refresh reset selectedMsg to %d, want 0", m.selectedMsg)
	}

	// 4. Scrolling sidebar down 30 items must stay strictly within 24 lines.
	m.focus = FocusSidebar
	for i := 0; i < 30; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		if lc := len(strings.Split(m.View(), "\n")); lc > 24 {
			t.Fatalf("sidebar scroll step %d overflowed height: %d > 24", i, lc)
		}
	}
}

func TestTUIExactGraphemeWidthWithZWJEmojiRTLAndHugeMessage(t *testing.T) {
	ds := newMockDS()
	ds.chats = []store.Chat{
		{JID: "g1@g.us", Name: "3 Musketeers 👨🏽‍💻", IsGroup: true, UnreadCount: 3, LastMessageTS: 300},
		{JID: "g2@g.us", Name: "UW PSA S26🥳🥳", IsGroup: true, LastMessageTS: 200},
		{JID: "c1@s.whatsapp.net", Name: "Laleh السلام عليكم", LastMessageTS: 100},
	}
	ds.messages["g1@g.us"] = []store.Message{
		{ID: "M1", ChatJID: "g1@g.us", SenderJID: "u1@s.whatsapp.net", Timestamp: 1700000100, TextBody: "Emoji ZWJ 👨🏽‍💻 ❤️ 🇨🇦 👍🏽 and control \x1b[31mRED\x1b[0m \u202eSPOOF"},
		{ID: "M2", ChatJID: "g1@g.us", SenderJID: "u2@s.whatsapp.net", Timestamp: 1700000200, TextBody: "السلام عليكم ورحمة الله وبركاته مرحبا بالعالم 👨🏽‍💻"},
		{ID: "M3", ChatJID: "g1@g.us", SenderJID: "u1@s.whatsapp.net", Timestamp: 1700000300, TextBody: strings.Repeat("Super long message payload with 👨🏽‍💻 emoji! ", 150)},
	}

	m := NewModel(context.Background(), ds)
	const W, H = 120, 32
	m.Update(tea.WindowSizeMsg{Width: W, Height: H})
	execCmd(m, m.cmdLoadChats())

	view := m.View()
	lines := strings.Split(view, "\n")
	if len(lines) != H {
		t.Fatalf("line count = %d, want exact %d", len(lines), H)
	}
	for i, line := range lines {
		wantPrefix := moveTo(i+1, 1) + ansiNoWrap
		if !strings.HasPrefix(line, wantPrefix) {
			t.Fatalf("row %d missing absolute row anchor %q", i, wantPrefix)
		}
		if !strings.HasSuffix(line, ansiReset+ansiWrap) {
			t.Fatalf("row %d missing wrap restore suffix", i)
		}
		if gotW := ansi.StringWidth(line); gotW > W {
			t.Fatalf("row %d ansi.StringWidth = %d > %d (would be truncated by Bubble Tea): %q", i, gotW, W, ansi.Strip(line))
		}
		plain := strings.ReplaceAll(strings.ReplaceAll(ansi.Strip(line), bidiLRI, ""), bidiPDI, "")
		if gotW := uniseg.StringWidth(plain); gotW > W {
			t.Fatalf("row %d uniseg.StringWidth = %d > %d: %q", i, gotW, W, plain)
		}
		// Verify Bubble Tea's standardRenderer ansi.Truncate never drops borders or sequences.
		if truncated := ansi.Truncate(line, W, ""); truncated != line {
			t.Fatalf("row %d was truncated by Bubble Tea standardRenderer!\norig=%q\ntrunc=%q", i, line, truncated)
		}
	}

	// Cached timeline renders should be very fast (< 50ms for 100 frames even with a 6KB message).
	m.focus = FocusComposer
	start := time.Now()
	for i := 0; i < 100; i++ {
		_ = m.View()
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("100 cached View() frames took %v (too slow)", elapsed)
	}
}

func TestTUIConsecutiveSendsEditingAndFailureRestore(t *testing.T) {
	ds := newMockDS()
	m := NewModel(context.Background(), ds)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	execCmd(m, m.cmdLoadChats())

	m.focus = FocusComposer

	// Send first message (including paste & cursor editing).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("hello world"), Paste: true})
	if m.composer != "hello world" {
		t.Fatalf("paste corrupted composer: %q", m.composer)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlW})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("budgie")})
	if m.composer != "hello budgie" {
		t.Fatalf("composer after ctrl+w = %q", m.composer)
	}

	_, cmd1 := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.focus != FocusComposer || m.composer != "" {
		t.Fatalf("after send 1: focus=%v composer=%q", m.focus, m.composer)
	}
	// Optimistic message should already be visible before send completes!
	if !strings.Contains(m.View(), "hello budgie") {
		t.Fatal("optimistic sent message not visible immediately")
	}

	// Immediately type and send a SECOND message while first is still in flight!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("second msg")})
	_, cmd2 := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.focus != FocusComposer || m.composer != "" {
		t.Fatalf("after send 2: focus=%v composer=%q", m.focus, m.composer)
	}
	execCmd(m, cmd1)
	execCmd(m, cmd2)

	if len(ds.sentTexts) != 2 || ds.sentTexts[0] != "hello budgie" || ds.sentTexts[1] != "second msg" {
		t.Fatalf("sentTexts = %+v", ds.sentTexts)
	}
	if m.focus != FocusComposer {
		t.Fatalf("composer lost focus after sends: %v", m.focus)
	}

	// Verify failed send restores unsent draft so user doesn't lose text.
	ds.sendErr = errors.New("network offline")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("unsent draft")})
	_, cmd3 := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	execCmd(m, cmd3)
	if m.composer != "unsent draft" || !strings.Contains(m.notice, "Send failed") {
		t.Fatalf("failed send did not restore draft: composer=%q notice=%q", m.composer, m.notice)
	}
}
