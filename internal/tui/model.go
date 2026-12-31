package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"budgie/internal/ipc"
	"budgie/internal/media"
	"budgie/internal/store"
)

const NarrowThreshold = 90

type FocusPane int

const (
	FocusSidebar FocusPane = iota
	FocusTimeline
	FocusComposer
)

type OverlayKind int

const (
	OverlayNone OverlayKind = iota
	OverlayQuickJump
	OverlaySearch
	OverlayReact
)

var quickEmojis = []string{"👍", "❤️", "😂", "😮", "😢", "🙏", "🔥", "🎉"}

// Bubble Tea async messages.
type (
	chatsLoadedMsg struct {
		chats []store.Chat
		err   error
	}
	messagesLoadedMsg struct {
		chatJID          string
		msgs             []store.Message
		participants     []store.GroupParticipant
		hasParticipants  bool
		jumpMsgID        string
		snapToBottom     bool
		err              error
	}
	sendFinishedMsg struct {
		pendingID string
		chatJID   string
		msgID     string
		text      string
		err       error
	}
	statusLoadedMsg struct {
		status ipc.DaemonStatusResult
	}
	searchResultsMsg struct {
		query string
		hits  []store.SearchResult
		err   error
	}
	ipcEventMsg struct {
		evt ipc.Event
	}
	ipcSubReadyMsg struct {
		ch <-chan ipc.Event
	}
	mediaReadyMsg struct {
		msgID string
		path  string
		err   error
	}
	actionNoticeMsg struct {
		text string
	}
)

type timelineLine struct {
	plain       string // sanitized single-line plain text (for selected-row highlight)
	styled      string // pre-styled single-line text (for normal rendering)
	msgIdx      int    // index into Model.messages (-1 for sender header)
	isBodyLine  bool
	isFirstBody bool
}

type lineSpan struct {
	start int
	end   int
}

// Model implements tea.Model for Budgie's 3-pane adaptive WhatsApp TUI.
type Model struct {
	ctx      context.Context
	ds       DataSource
	copyFn   func(string) error
	openFn   func(string) error
	gfxProto media.GraphicsProto

	width  int
	height int

	focus          FocusPane
	sidebarOverlay bool // used when width < NarrowThreshold
	overlay        OverlayKind

	status        ipc.DaemonStatusResult
	chats         []store.Chat
	selectedChat  int
	sidebarScroll int
	activeChatJID string

	messages       []store.Message
	pendingMsgs    []store.Message // optimistic sends still in flight
	pendingSeq     int
	selectedMsg    int
	timelineScroll int
	participants   []store.GroupParticipant
	typing         map[string]time.Time // chatJID -> expiry

	// Cached wrapped timeline lines (rebuilt only when msgGen, activeChatJID, or width changes).
	msgGen         uint64
	tlCacheChatJID string
	tlCacheGen     uint64
	tlCacheWidth   int
	tlCacheLines   []timelineLine
	tlCacheSpans   []lineSpan

	// Coalescing flags so bursts of IPC events don't spawn storms of socket RPCs.
	chatsLoading bool
	chatsDirty   bool
	msgsLoading  bool
	msgsDirty    bool

	composer       string
	composerCursor int // rune offset inside m.composer
	replyTarget    *store.Message
	mentionActive  bool
	mentionQuery   string
	mentionIdx     int
	mentionList    []store.GroupParticipant

	// Quick-jump overlay state (/ or Ctrl+P).
	jumpQuery string
	jumpIdx   int

	// Global FTS5 search overlay state (Ctrl+F).
	searchQuery   string
	searchResults []store.SearchResult
	searchIdx     int

	// Reaction picker overlay state (e).
	reactIdx int

	inlinePreview string
	notice        string
	subCh         <-chan ipc.Event
}

// NewModel builds an initialized Budgie TUI model.
func NewModel(ctx context.Context, ds DataSource) *Model {
	if ctx == nil {
		ctx = context.Background()
	}
	return &Model{
		ctx:      ctx,
		ds:       ds,
		copyFn:   CopyToClipboard,
		openFn:   media.OpenExternal,
		gfxProto: media.DetectGraphicsProto(nil),
		width:    120,
		height:   36,
		focus:    FocusSidebar,
		typing:   make(map[string]time.Time),
	}
}

// Run launches the interactive Bubble Tea program in alt-screen mode.
func Run(ctx context.Context, ds DataSource) error {
	m := NewModel(ctx, ds)
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(
		m.requestLoadChats(),
		m.cmdLoadStatus(),
		m.cmdSubscribe(),
	)
}

func (m *Model) requestLoadChats() tea.Cmd {
	if m.chatsLoading {
		m.chatsDirty = true
		return nil
	}
	m.chatsLoading = true
	m.chatsDirty = false
	return m.cmdLoadChats()
}

func (m *Model) requestLoadMessages(chatJID, jumpMsgID string, loadParts bool) tea.Cmd {
	if chatJID == "" {
		return nil
	}
	if m.msgsLoading && jumpMsgID == "" && !loadParts {
		m.msgsDirty = true
		return nil
	}
	m.msgsLoading = true
	m.msgsDirty = false
	return m.cmdLoadMessagesOpts(chatJID, jumpMsgID, loadParts)
}

func (m *Model) cmdLoadChats() tea.Cmd {
	return func() tea.Msg {
		chats, err := m.ds.ListChats(m.ctx, 200)
		return chatsLoadedMsg{chats: chats, err: err}
	}
}

func (m *Model) cmdLoadStatus() tea.Cmd {
	return func() tea.Msg {
		st, _ := m.ds.Status(m.ctx)
		return statusLoadedMsg{status: st}
	}
}

func (m *Model) cmdLoadMessages(chatJID, jumpMsgID string) tea.Cmd {
	return m.cmdLoadMessagesOpts(chatJID, jumpMsgID, true)
}

func (m *Model) cmdLoadMessagesOpts(chatJID, jumpMsgID string, loadParts bool) tea.Cmd {
	return func() tea.Msg {
		msgs, err := m.ds.ListMessages(m.ctx, chatJID, 100)
		var parts []store.GroupParticipant
		hasParts := false
		if loadParts && strings.HasSuffix(chatJID, "@g.us") {
			parts, _ = m.ds.ListParticipants(m.ctx, chatJID)
			hasParts = true
		}
		return messagesLoadedMsg{
			chatJID:         chatJID,
			msgs:            msgs,
			participants:    parts,
			hasParticipants: hasParts,
			jumpMsgID:       jumpMsgID,
			err:             err,
		}
	}
}

func (m *Model) cmdSubscribe() tea.Cmd {
	return func() tea.Msg {
		ch, err := m.ds.Subscribe(m.ctx)
		if err != nil {
			return nil
		}
		return ipcSubReadyMsg{ch: ch}
	}
}

func waitNextEvent(ch <-chan ipc.Event) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		evt, ok := <-ch
		if !ok {
			return nil
		}
		return ipcEventMsg{evt: evt}
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.width >= NarrowThreshold {
			m.sidebarOverlay = false
		}
		return m, nil

	case statusLoadedMsg:
		m.status = msg.status
		return m, nil

	case ipcSubReadyMsg:
		m.subCh = msg.ch
		return m, waitNextEvent(m.subCh)

	case ipcEventMsg:
		cmd := m.handleIPCEvent(msg.evt)
		return m, tea.Batch(cmd, waitNextEvent(m.subCh))

	case chatsLoadedMsg:
		m.chatsLoading = false
		var followUp tea.Cmd
		if m.chatsDirty {
			followUp = m.requestLoadChats()
		}
		if msg.err != nil {
			m.notice = "Error loading chats: " + msg.err.Error()
			return m, followUp
		}
		prevSelectedJID := ""
		if m.selectedChat >= 0 && m.selectedChat < len(m.chats) {
			prevSelectedJID = m.chats[m.selectedChat].JID
		}
		m.chats = msg.chats
		if prevSelectedJID != "" {
			for i, c := range m.chats {
				if c.JID == prevSelectedJID {
					m.selectedChat = i
					break
				}
			}
		}
		if m.selectedChat >= len(m.chats) && len(m.chats) > 0 {
			m.selectedChat = len(m.chats) - 1
		}
		if m.selectedChat < 0 {
			m.selectedChat = 0
		}
		if m.activeChatJID == "" && len(m.chats) > 0 {
			return m, tea.Batch(followUp, m.openChat(m.chats[0], ""))
		}
		return m, followUp

	case messagesLoadedMsg:
		m.msgsLoading = false
		var followUp tea.Cmd
		if m.msgsDirty {
			followUp = m.requestLoadMessages(m.activeChatJID, "", false)
		}
		if msg.err != nil {
			m.notice = "Error loading messages: " + msg.err.Error()
			return m, followUp
		}
		if msg.chatJID != m.activeChatJID {
			return m, followUp
		}

		prevMsgID := ""
		wasAtBottom := len(m.messages) == 0 || m.selectedMsg >= len(m.messages)-1
		if m.selectedMsg >= 0 && m.selectedMsg < len(m.messages) {
			prevMsgID = m.messages[m.selectedMsg].ID
		}

		merged := append([]store.Message(nil), msg.msgs...)
		// Keep any in-flight optimistic sends visible at the bottom until confirmed.
		for _, pm := range m.pendingMsgs {
			if pm.ChatJID == m.activeChatJID {
				merged = append(merged, pm)
			}
		}
		m.messages = merged
		if msg.hasParticipants {
			m.participants = msg.participants
		}
		m.msgGen++

		if msg.jumpMsgID != "" {
			for i, mm := range m.messages {
				if mm.ID == msg.jumpMsgID {
					m.selectedMsg = i
					break
				}
			}
		} else if msg.snapToBottom || wasAtBottom {
			if len(m.messages) > 0 {
				m.selectedMsg = len(m.messages) - 1
			} else {
				m.selectedMsg = 0
				m.timelineScroll = 0
			}
		} else if prevMsgID != "" {
			found := false
			for i, mm := range m.messages {
				if mm.ID == prevMsgID {
					m.selectedMsg = i
					found = true
					break
				}
			}
			if !found && len(m.messages) > 0 {
				m.selectedMsg = min(m.selectedMsg, len(m.messages)-1)
			}
		}
		return m, followUp

	case sendFinishedMsg:
		// Remove matching pending bubble from pendingMsgs.
		filtered := m.pendingMsgs[:0]
		for _, pm := range m.pendingMsgs {
			if pm.ID != msg.pendingID {
				filtered = append(filtered, pm)
			}
		}
		m.pendingMsgs = filtered

		if msg.err != nil {
			m.notice = "Send failed: " + msg.err.Error()
			// Remove failed optimistic bubble from visible messages.
			if msg.chatJID == m.activeChatJID {
				kept := m.messages[:0]
				for _, mm := range m.messages {
					if mm.ID != msg.pendingID {
						kept = append(kept, mm)
					}
				}
				m.messages = kept
				if m.selectedMsg >= len(m.messages) && len(m.messages) > 0 {
					m.selectedMsg = len(m.messages) - 1
				}
				m.msgGen++
				// Restore draft if user hasn't started typing a new message.
				if m.composer == "" {
					m.setComposer(msg.text)
				}
			}
			return m, nil
		}

		// Update optimistic message in-place immediately (or drop if already loaded by IPC).
		if msg.chatJID == m.activeChatJID {
			alreadyLoaded := false
			if msg.msgID != "" {
				for _, mm := range m.messages {
					if mm.ID == msg.msgID {
						alreadyLoaded = true
						break
					}
				}
			}
			if alreadyLoaded {
				kept := m.messages[:0]
				for _, mm := range m.messages {
					if mm.ID != msg.pendingID {
						kept = append(kept, mm)
					}
				}
				m.messages = kept
			} else {
				for i := range m.messages {
					if m.messages[i].ID == msg.pendingID {
						if msg.msgID != "" {
							m.messages[i].ID = msg.msgID
						}
						m.messages[i].Status = "sent"
						break
					}
				}
			}
			if m.selectedMsg >= len(m.messages) && len(m.messages) > 0 {
				m.selectedMsg = len(m.messages) - 1
			}
			m.msgGen++
			m.notice = ""
		}
		return m, tea.Batch(
			m.requestLoadMessages(m.activeChatJID, "", false),
			m.requestLoadChats(),
		)

	case searchResultsMsg:
		if msg.query != m.searchQuery {
			return m, nil
		}
		if msg.err != nil {
			m.notice = "Search error: " + msg.err.Error()
			return m, nil
		}
		m.searchResults = msg.hits
		m.searchIdx = 0
		return m, nil

	case mediaReadyMsg:
		if msg.err != nil {
			m.notice = "Media download failed: " + msg.err.Error()
			return m, nil
		}
		m.notice = "Media ready: " + msg.path
		if m.gfxProto != media.ProtoNone {
			if rendered, err := media.RenderInlineImage(msg.path, m.gfxProto, 36, 14); err == nil && rendered != "" {
				m.inlinePreview = rendered
				return m, nil
			}
		}
		if m.openFn != nil {
			_ = m.openFn(msg.path)
		}
		return m, m.requestLoadMessages(m.activeChatJID, "", false)

	case actionNoticeMsg:
		m.notice = msg.text
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) handleIPCEvent(evt ipc.Event) tea.Cmd {
	switch evt.Type {
	case "typing":
		if evt.State == "composing" {
			m.typing[evt.ChatJID] = time.Now().Add(6 * time.Second)
		} else {
			delete(m.typing, evt.ChatJID)
		}
		return nil
	case "connected":
		m.status.Connected = true
		m.status.DeviceJID = evt.JID
		return nil
	case "disconnected":
		m.status.Connected = false
		return nil
	case "message":
		delete(m.typing, evt.ChatJID)
		cmds := []tea.Cmd{m.requestLoadChats()}
		if evt.ChatJID == m.activeChatJID {
			cmds = append(cmds, m.requestLoadMessages(m.activeChatJID, "", false))
		}
		return tea.Batch(cmds...)
	case "receipt":
		// Only refresh active chat timeline when a receipt targets the open chat;
		// avoid hammering ListChats(200) on every ack/delivery tick!
		if evt.ChatJID == "" || evt.ChatJID == m.activeChatJID {
			return m.requestLoadMessages(m.activeChatJID, "", false)
		}
		return nil
	case "chat_update":
		cmds := []tea.Cmd{m.requestLoadChats()}
		if evt.ChatJID == "" || evt.ChatJID == m.activeChatJID {
			cmds = append(cmds, m.requestLoadMessages(m.activeChatJID, "", false))
		}
		return tea.Batch(cmds...)
	}
	return nil
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()

	// Always allow Ctrl+C quit.
	if k == "ctrl+c" {
		m.saveCurrentDraftSync()
		return m, tea.Quit
	}

	// Route modal overlays first.
	switch m.overlay {
	case OverlayQuickJump:
		return m.handleQuickJumpKey(msg)
	case OverlaySearch:
		return m.handleSearchKey(msg)
	case OverlayReact:
		return m.handleReactKey(msg)
	}

	// Global shortcuts.
	switch k {
	case "ctrl+p":
		m.overlay = OverlayQuickJump
		m.jumpQuery = ""
		m.jumpIdx = 0
		return m, nil
	case "ctrl+f":
		m.overlay = OverlaySearch
		m.searchQuery = ""
		m.searchResults = nil
		m.searchIdx = 0
		return m, nil
	case "ctrl+b":
		if m.width < NarrowThreshold {
			m.sidebarOverlay = !m.sidebarOverlay
			if m.sidebarOverlay {
				m.focus = FocusSidebar
			} else {
				m.focus = FocusTimeline
			}
		}
		return m, nil
	case "tab":
		if m.focus == FocusComposer && m.mentionActive && len(m.mentionList) > 0 {
			m.acceptMention()
			return m, nil
		}
		m.cycleFocus(1)
		return m, nil
	case "shift+tab":
		m.cycleFocus(-1)
		return m, nil
	}

	// Non-composer global `/` quick-jump & `q` quit.
	if m.focus != FocusComposer {
		if k == "/" {
			m.overlay = OverlayQuickJump
			m.jumpQuery = ""
			m.jumpIdx = 0
			return m, nil
		}
		if k == "q" {
			m.saveCurrentDraftSync()
			return m, tea.Quit
		}
	}

	switch m.focus {
	case FocusSidebar:
		return m.handleSidebarKey(msg)
	case FocusTimeline:
		return m.handleTimelineKey(msg)
	case FocusComposer:
		return m.handleComposerKey(msg)
	}
	return m, nil
}

func (m *Model) cycleFocus(dir int) {
	next := (int(m.focus) + dir + 3) % 3
	m.focus = FocusPane(next)
	if m.width < NarrowThreshold {
		m.sidebarOverlay = m.focus == FocusSidebar
	}
}

func (m *Model) handleSidebarKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "j", "down":
		if m.selectedChat < len(m.chats)-1 {
			m.selectedChat++
		}
	case "k", "up":
		if m.selectedChat > 0 {
			m.selectedChat--
		}
	case "ctrl+d", "pgdown":
		if len(m.chats) > 0 {
			m.selectedChat = min(len(m.chats)-1, m.selectedChat+10)
		}
	case "ctrl+u", "pgup":
		m.selectedChat = max(0, m.selectedChat-10)
	case "g":
		m.selectedChat = 0
	case "G":
		if len(m.chats) > 0 {
			m.selectedChat = len(m.chats) - 1
		}
	case "enter", "l", "right":
		if m.selectedChat >= 0 && m.selectedChat < len(m.chats) {
			c := m.chats[m.selectedChat]
			m.focus = FocusTimeline
			m.sidebarOverlay = false
			return m, m.openChat(c, "")
		}
	}
	return m, nil
}

func (m *Model) handleTimelineKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "j", "down":
		if m.selectedMsg < len(m.messages)-1 {
			m.selectedMsg++
			m.inlinePreview = ""
		}
	case "k", "up":
		if m.selectedMsg > 0 {
			m.selectedMsg--
			m.inlinePreview = ""
		}
	case "ctrl+d", "pgdown":
		if len(m.messages) > 0 {
			m.selectedMsg = min(len(m.messages)-1, m.selectedMsg+8)
			m.inlinePreview = ""
		}
	case "ctrl+u", "pgup":
		m.selectedMsg = max(0, m.selectedMsg-8)
		m.inlinePreview = ""
	case "g":
		m.selectedMsg = 0
		m.timelineScroll = 0
		m.inlinePreview = ""
	case "G":
		if len(m.messages) > 0 {
			m.selectedMsg = len(m.messages) - 1
		}
		m.inlinePreview = ""
	case "h", "left":
		m.focus = FocusSidebar
		if m.width < NarrowThreshold {
			m.sidebarOverlay = true
		}
	case "l", "right", "i", "enter":
		m.focus = FocusComposer
		m.clampComposerCursor()
	case "r":
		if cur := m.currentMessage(); cur != nil {
			cp := *cur
			m.replyTarget = &cp
			m.focus = FocusComposer
			m.clampComposerCursor()
		}
	case "e":
		if m.currentMessage() != nil {
			m.overlay = OverlayReact
			m.reactIdx = 0
		}
	case "y":
		if cur := m.currentMessage(); cur != nil {
			text := cur.TextBody
			if text == "" {
				text = cur.MediaPath
			}
			if m.copyFn != nil {
				_ = m.copyFn(text)
			}
			m.notice = "Yanked message to clipboard"
		}
	case "o":
		if cur := m.currentMessage(); cur != nil && cur.MediaType != "" {
			msgID := cur.ID
			m.notice = "Downloading attachment..."
			return m, func() tea.Msg {
				res, err := m.ds.DownloadMedia(m.ctx, msgID)
				return mediaReadyMsg{msgID: msgID, path: res.Path, err: err}
			}
		}
	}
	return m, nil
}

func (m *Model) setComposer(s string) {
	m.composer = s
	m.composerCursor = len([]rune(s))
}

func (m *Model) clampComposerCursor() {
	n := len([]rune(m.composer))
	if m.composerCursor < 0 {
		m.composerCursor = 0
	}
	if m.composerCursor > n {
		m.composerCursor = n
	}
}

func (m *Model) insertComposerRunes(ins []rune) {
	if len(ins) == 0 {
		return
	}
	r := []rune(m.composer)
	m.clampComposerCursor()
	cur := m.composerCursor
	next := make([]rune, 0, len(r)+len(ins))
	next = append(next, r[:cur]...)
	next = append(next, ins...)
	next = append(next, r[cur:]...)
	m.composer = string(next)
	m.composerCursor = cur + len(ins)
	m.updateMentionState()
}

func (m *Model) handleComposerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()

	// Handle @ mention popup navigation when active.
	if m.mentionActive && len(m.mentionList) > 0 {
		switch k {
		case "up":
			if m.mentionIdx > 0 {
				m.mentionIdx--
			}
			return m, nil
		case "down":
			if m.mentionIdx < len(m.mentionList)-1 {
				m.mentionIdx++
			}
			return m, nil
		case "enter", "tab":
			m.acceptMention()
			return m, nil
		case "esc":
			m.mentionActive = false
			return m, nil
		}
	}

	switch k {
	case "esc":
		if m.replyTarget != nil {
			m.replyTarget = nil
			return m, nil
		}
		m.focus = FocusTimeline
		return m, nil
	case "alt+enter", "shift+enter", "ctrl+j":
		m.insertComposerRunes([]rune{'\n'})
		return m, nil
	case "enter":
		text := strings.TrimSpace(m.composer)
		if text == "" || m.activeChatJID == "" {
			return m, nil
		}
		chatJID := m.activeChatJID
		reply := m.replyTarget

		// Optimistically append message immediately so UI is instant and never freezes.
		m.pendingSeq++
		pendingID := fmt.Sprintf("pending-%d", m.pendingSeq)
		optMsg := store.Message{
			ID:        pendingID,
			ChatJID:   chatJID,
			Timestamp: time.Now().Unix(),
			TextBody:  text,
			IsFromMe:  true,
			Status:    "sending",
		}
		if reply != nil {
			optMsg.ReplyToID = reply.ID
			optMsg.ReplyToSender = reply.SenderJID
			optMsg.ReplyToPreview = reply.TextBody
		}
		m.pendingMsgs = append(m.pendingMsgs, optMsg)
		m.messages = append(m.messages, optMsg)
		m.selectedMsg = len(m.messages) - 1
		m.msgGen++

		m.setComposer("")
		m.replyTarget = nil
		m.mentionActive = false
		m.notice = ""

		return m, func() tea.Msg {
			var res ipc.SendResult
			var err error
			if reply != nil {
				res, err = m.ds.SendReply(m.ctx, reply.ID, text)
			} else {
				res, err = m.ds.SendText(m.ctx, chatJID, text)
			}
			return sendFinishedMsg{
				pendingID: pendingID,
				chatJID:   chatJID,
				msgID:     res.MessageID,
				text:      text,
				err:       err,
			}
		}
	case "backspace", "ctrl+h":
		r := []rune(m.composer)
		m.clampComposerCursor()
		if m.composerCursor > 0 {
			cur := m.composerCursor
			m.composer = string(append(r[:cur-1], r[cur:]...))
			m.composerCursor = cur - 1
			m.updateMentionState()
		}
		return m, nil
	case "delete":
		r := []rune(m.composer)
		m.clampComposerCursor()
		if m.composerCursor < len(r) {
			cur := m.composerCursor
			m.composer = string(append(r[:cur], r[cur+1:]...))
			m.updateMentionState()
		}
		return m, nil
	case "left":
		m.clampComposerCursor()
		if m.composerCursor > 0 {
			m.composerCursor--
		}
		return m, nil
	case "right":
		r := []rune(m.composer)
		m.clampComposerCursor()
		if m.composerCursor < len(r) {
			m.composerCursor++
		}
		return m, nil
	case "home", "ctrl+a":
		m.composerCursor = 0
		return m, nil
	case "end", "ctrl+e":
		m.composerCursor = len([]rune(m.composer))
		return m, nil
	case "ctrl+u":
		m.setComposer("")
		m.mentionActive = false
		return m, nil
	case "ctrl+w":
		r := []rune(m.composer)
		m.clampComposerCursor()
		end := m.composerCursor
		start := end
		for start > 0 && (r[start-1] == ' ' || r[start-1] == '\n') {
			start--
		}
		for start > 0 && r[start-1] != ' ' && r[start-1] != '\n' {
			start--
		}
		m.composer = string(append(r[:start], r[end:]...))
		m.composerCursor = start
		m.updateMentionState()
		return m, nil
	default:
		if msg.Type == tea.KeySpace {
			m.insertComposerRunes([]rune{' '})
		} else if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
			// Use msg.Runes directly so bracketed paste doesn't wrap text in "[...]".
			m.insertComposerRunes(msg.Runes)
		}
	}
	return m, nil
}

func (m *Model) handleQuickJumpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	cands := m.filteredJumpChats()
	switch msg.String() {
	case "esc":
		m.overlay = OverlayNone
		return m, nil
	case "up", "ctrl+k":
		if m.jumpIdx > 0 {
			m.jumpIdx--
		}
	case "down", "ctrl+j":
		if m.jumpIdx < len(cands)-1 {
			m.jumpIdx++
		}
	case "enter":
		m.overlay = OverlayNone
		if m.jumpIdx >= 0 && m.jumpIdx < len(cands) {
			chosen := cands[m.jumpIdx]
			for i, c := range m.chats {
				if c.JID == chosen.JID {
					m.selectedChat = i
					break
				}
			}
			m.focus = FocusTimeline
			m.sidebarOverlay = false
			return m, m.openChat(chosen, "")
		}
	case "backspace", "ctrl+h":
		if r := []rune(m.jumpQuery); len(r) > 0 {
			m.jumpQuery = string(r[:len(r)-1])
			m.jumpIdx = 0
		}
	default:
		if msg.Type == tea.KeySpace {
			m.jumpQuery += " "
			m.jumpIdx = 0
		} else if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
			m.jumpQuery += string(msg.Runes)
			m.jumpIdx = 0
		}
	}
	return m, nil
}

func (m *Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.overlay = OverlayNone
		return m, nil
	case "up", "ctrl+k":
		if m.searchIdx > 0 {
			m.searchIdx--
		}
		return m, nil
	case "down", "ctrl+j":
		if m.searchIdx < len(m.searchResults)-1 {
			m.searchIdx++
		}
		return m, nil
	case "enter":
		if m.searchIdx >= 0 && m.searchIdx < len(m.searchResults) {
			hit := m.searchResults[m.searchIdx]
			m.overlay = OverlayNone
			m.focus = FocusTimeline
			m.sidebarOverlay = false
			targetChat := store.Chat{JID: hit.ChatJID, Name: hit.ChatName}
			for i, c := range m.chats {
				if c.JID == hit.ChatJID {
					m.selectedChat = i
					targetChat = c
					break
				}
			}
			return m, m.openChat(targetChat, hit.MessageID)
		}
		return m, nil
	case "backspace", "ctrl+h":
		if r := []rune(m.searchQuery); len(r) > 0 {
			m.searchQuery = string(r[:len(r)-1])
		}
	default:
		if msg.Type == tea.KeySpace {
			m.searchQuery += " "
		} else if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
			m.searchQuery += string(msg.Runes)
		} else {
			return m, nil
		}
	}
	q := strings.TrimSpace(m.searchQuery)
	if q == "" {
		m.searchResults = nil
		return m, nil
	}
	return m, func() tea.Msg {
		hits, err := m.ds.SearchMessages(m.ctx, q, 25)
		return searchResultsMsg{query: q, hits: hits, err: err}
	}
}

func (m *Model) handleReactKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.overlay = OverlayNone
		return m, nil
	case "h", "left":
		if m.reactIdx > 0 {
			m.reactIdx--
		}
	case "l", "right":
		if m.reactIdx < len(quickEmojis)-1 {
			m.reactIdx++
		}
	case "enter":
		m.overlay = OverlayNone
		if cur := m.currentMessage(); cur != nil {
			emoji := quickEmojis[m.reactIdx]
			msgID := cur.ID
			chatJID := m.activeChatJID
			return m, func() tea.Msg {
				if err := m.ds.SendReaction(m.ctx, msgID, emoji); err != nil {
					return actionNoticeMsg{text: "React failed: " + err.Error()}
				}
				msgs, _ := m.ds.ListMessages(m.ctx, chatJID, 100)
				return messagesLoadedMsg{chatJID: chatJID, msgs: msgs}
			}
		}
	}
	return m, nil
}

func (m *Model) openChat(c store.Chat, jumpMsgID string) tea.Cmd {
	prevJID := m.activeChatJID
	prevDraft := m.composer
	if prevJID != "" && prevJID != c.JID {
		for i := range m.chats {
			if m.chats[i].JID == prevJID {
				m.chats[i].DraftText = prevDraft
				break
			}
		}
	}

	m.activeChatJID = c.JID
	m.messages = nil
	m.selectedMsg = 0
	m.timelineScroll = 0
	m.msgGen++
	m.setComposer(c.DraftText)
	m.replyTarget = nil
	m.mentionActive = false
	m.inlinePreview = ""

	cmds := []tea.Cmd{m.requestLoadMessages(c.JID, jumpMsgID, true)}
	if prevJID != "" && prevJID != c.JID {
		cmds = append(cmds, func() tea.Msg {
			_ = m.ds.SaveDraft(m.ctx, prevJID, prevDraft)
			return nil
		})
	}
	if c.UnreadCount > 0 {
		cmds = append(cmds, func() tea.Msg {
			_ = m.ds.MarkRead(m.ctx, c.JID)
			chats, err := m.ds.ListChats(m.ctx, 200)
			return chatsLoadedMsg{chats: chats, err: err}
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) saveCurrentDraftSync() {
	if m.activeChatJID != "" {
		_ = m.ds.SaveDraft(m.ctx, m.activeChatJID, m.composer)
	}
}

func (m *Model) currentMessage() *store.Message {
	if m.selectedMsg < 0 || m.selectedMsg >= len(m.messages) {
		return nil
	}
	return &m.messages[m.selectedMsg]
}

func (m *Model) filteredJumpChats() []store.Chat {
	q := strings.ToLower(strings.TrimSpace(m.jumpQuery))
	if q == "" {
		return m.chats
	}
	var out []store.Chat
	for _, c := range m.chats {
		if fuzzyContains(q, strings.ToLower(c.Name+" "+c.JID)) {
			out = append(out, c)
		}
	}
	return out
}

func fuzzyContains(needle, haystack string) bool {
	if strings.Contains(haystack, needle) {
		return true
	}
	nr := []rune(needle)
	ni := 0
	for _, ch := range haystack {
		if ni < len(nr) && ch == nr[ni] {
			ni++
		}
	}
	return ni == len(nr)
}

func (m *Model) updateMentionState() {
	if !strings.HasSuffix(m.activeChatJID, "@g.us") || len(m.participants) == 0 {
		m.mentionActive = false
		return
	}
	atIdx := strings.LastIndex(m.composer, "@")
	if atIdx < 0 {
		m.mentionActive = false
		return
	}
	prefix := m.composer[atIdx+1:]
	if strings.ContainsAny(prefix, " \n\t") {
		m.mentionActive = false
		return
	}
	pl := strings.ToLower(prefix)
	var matches []store.GroupParticipant
	for _, p := range m.participants {
		if pl == "" || strings.Contains(strings.ToLower(p.DisplayName), pl) || strings.Contains(strings.ToLower(p.ParticipantJID), pl) {
			matches = append(matches, p)
		}
	}
	m.mentionList = matches
	m.mentionQuery = prefix
	m.mentionActive = len(matches) > 0
	if m.mentionIdx >= len(matches) {
		m.mentionIdx = 0
	}
}

func (m *Model) acceptMention() {
	if !m.mentionActive || m.mentionIdx < 0 || m.mentionIdx >= len(m.mentionList) {
		return
	}
	atIdx := strings.LastIndex(m.composer, "@")
	if atIdx < 0 {
		return
	}
	p := m.mentionList[m.mentionIdx]
	label := p.DisplayName
	if label == "" {
		label = p.ParticipantJID
	}
	m.setComposer(m.composer[:atIdx] + "@" + label + " ")
	m.mentionActive = false
}

func (m *Model) activeChat() store.Chat {
	for _, c := range m.chats {
		if c.JID == m.activeChatJID {
			return c
		}
	}
	return store.Chat{JID: m.activeChatJID}
}

func (m *Model) isTyping(chatJID string) bool {
	exp, ok := m.typing[chatJID]
	return ok && time.Now().Before(exp)
}

func formatTicks(status string) string {
	switch status {
	case "sending":
		return "…"
	case "read":
		return "✓✓"
	case "delivered":
		return "✓✓"
	default:
		return "✓"
	}
}

func formatReactionSummary(rs []store.Reaction) string {
	if len(rs) == 0 {
		return ""
	}
	counts := make(map[string]int)
	var order []string
	for _, r := range rs {
		if _, ok := counts[r.Emoji]; !ok {
			order = append(order, r.Emoji)
		}
		counts[r.Emoji]++
	}
	parts := make([]string, 0, len(order))
	for _, e := range order {
		if counts[e] > 1 {
			parts = append(parts, fmt.Sprintf("%s×%d", e, counts[e]))
		} else {
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, " ")
}
