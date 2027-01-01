package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"budgie/internal/media"
)

var (
	styleHeaderBG    = "\x1b[1;38;5;15;48;5;236m"
	styleFooterBG    = "\x1b[38;5;245;48;5;235m"
	styleSelectedBG  = "\x1b[1;38;5;15;48;5;237m"
	styleReplyBG     = "\x1b[38;5;222;48;5;236m"
	styleUnreadBadge = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	styleDim         = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleSenderMe    = lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true)
	styleSenderOther = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	styleQuote       = lipgloss.NewStyle().Foreground(lipgloss.Color("246"))
	styleMediaChip   = lipgloss.NewStyle().Foreground(lipgloss.Color("117")).Italic(true)
	styleOverlayBox  = lipgloss.NewStyle().Border(lipgloss.DoubleBorder()).BorderForeground(lipgloss.Color("42")).Padding(1, 2)
	styleReadTicks   = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
)

func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return "Loading Budgie..."
	}

	bodyH := max(6, m.height-2)
	header := m.renderHeader(1)
	footer := m.renderFooter(m.height)

	bodyLines := make([]string, bodyH)
	if m.overlay != OverlayNone {
		ov := strings.Split(m.renderOverlay(bodyH), "\n")
		for i := 0; i < bodyH; i++ {
			line := ""
			if i < len(ov) {
				line = ov[i]
			}
			bodyLines[i] = wrapAnchoredLine(2+i, line+ansiEraseRight)
		}
	} else {
		// Leave column m.width unused by pane borders so Bubble Tea's trailing
		// EraseLineRight (\x1b[K) never erases the rightmost │ and no terminal
		// can trigger right-margin wrap/scroll.
		usableW := max(20, m.width-1)
		narrow := m.width < NarrowThreshold
		if narrow && m.sidebarOverlay {
			sb := m.renderSidebarLines(2, 1, max(10, usableW-2), max(2, bodyH-2))
			for i := 0; i < bodyH; i++ {
				line := ""
				if i < len(sb) {
					line = sb[i]
				}
				bodyLines[i] = wrapAnchoredLine(2+i, line)
			}
		} else if narrow {
			mc := m.renderMainColumnLines(2, 1, usableW, bodyH)
			for i := 0; i < bodyH; i++ {
				line := ""
				if i < len(mc) {
					line = mc[i]
				}
				bodyLines[i] = wrapAnchoredLine(2+i, line)
			}
		} else {
			sideW := max(24, int(float64(usableW)*0.28))
			if sideW > usableW-30 {
				sideW = max(16, usableW/3)
			}
			mainW := max(20, usableW-sideW)
			sb := m.renderSidebarLines(2, 1, max(10, sideW-2), max(2, bodyH-2))
			mc := m.renderMainColumnLines(2, sideW+1, mainW, bodyH)
			for i := 0; i < bodyH; i++ {
				var sl, ml string
				if i < len(sb) {
					sl = sb[i]
				}
				if i < len(mc) {
					ml = mc[i]
				}
				bodyLines[i] = wrapAnchoredLine(2+i, sl+ml)
			}
		}
	}

	all := make([]string, 0, m.height)
	all = append(all, header)
	all = append(all, bodyLines...)
	all = append(all, footer)
	if len(all) > m.height {
		all = all[:m.height]
	}
	return strings.Join(all, "\n")
}

// renderFullWidthBar paints a full-width top/bottom status bar using BCE (\x1b[K) so it
// never writes a character into the bottom-right corner cell (which can trigger VT100 scroll).
func renderFullWidthBar(row int, bgANSI, text string, width int) string {
	inner := max(1, width-2)
	clean := trimCells(sanitizeSingleLine(text), inner)
	return wrapAnchoredLine(row, bgANSI+" "+isolateIfRTL(clean)+ansiEraseRight)
}

func (m *Model) renderHeader(row int) string {
	connBadge := "* offline"
	if m.status.Connected {
		connBadge = "* online"
	}
	chat := m.activeChat()
	title := chat.Name
	if title == "" {
		title = chat.JID
	}
	if title == "" {
		title = "No chat selected"
	}
	typing := ""
	if m.activeChatJID != "" && m.isTyping(m.activeChatJID) {
		typing = "  (typing...)"
	}
	sending := ""
	if len(m.pendingMsgs) > 0 {
		sending = "  [sending...]"
	}
	return renderFullWidthBar(row, styleHeaderBG, fmt.Sprintf("Budgie  %s  |  %s%s%s", connBadge, title, typing, sending), m.width)
}

func (m *Model) renderFooter(row int) string {
	hint := "Tab/h/l:focus  j/k:nav  /:jump  Ctrl+F:search  r:reply  e:react  y:yank  o:open  Enter:send  Alt+Enter:newline  q:quit"
	if m.notice != "" {
		hint = m.notice + "  |  " + hint
	}
	return renderFullWidthBar(row, styleFooterBG, hint, m.width)
}

func (m *Model) renderSidebarLines(startRow, startCol, innerW, innerH int) []string {
	maxRows := max(1, innerH-1)
	if m.selectedChat < m.sidebarScroll {
		m.sidebarScroll = m.selectedChat
	}
	if m.selectedChat >= m.sidebarScroll+maxRows {
		m.sidebarScroll = m.selectedChat - maxRows + 1
	}
	if m.sidebarScroll < 0 {
		m.sidebarScroll = 0
	}
	if maxStart := max(0, len(m.chats)-maxRows); m.sidebarScroll > maxStart {
		m.sidebarScroll = maxStart
	}

	title := fmt.Sprintf("Chats (%d)", len(m.chats))
	rows := make([]boxRow, 0, innerH)
	rows = append(rows, boxRow{content: "\x1b[1m" + trimCells(title, innerW) + ansiReset})

	for i := m.sidebarScroll; i < len(m.chats) && len(rows) < innerH; i++ {
		c := m.chats[i]
		name := c.Name
		if name == "" {
			name = c.JID
		}
		prefix := " "
		if c.IsPinned {
			prefix = "*"
		}
		if c.IsMuted {
			prefix = "M"
		}

		badgePlain := ""
		badgeStyled := ""
		if m.isTyping(c.JID) {
			badgePlain = " ..."
			badgeStyled = " ..."
		} else if c.UnreadCount > 0 {
			badgePlain = fmt.Sprintf(" (%d)", c.UnreadCount)
			badgeStyled = " " + styleUnreadBadge.Render(fmt.Sprintf("(%d)", c.UnreadCount))
		}

		nameBudget := max(4, innerW-2-safeCellWidth(badgePlain))
		cleanName := sanitizeSingleLine(name)
		truncName := trimCells(cleanName, nameBudget)

		if i == m.selectedChat {
			rows = append(rows, boxRow{
				content: isolateIfRTL(trimCells(prefix+" "+truncName+badgePlain, innerW)),
				bgANSI:  styleSelectedBG,
			})
		} else {
			rows = append(rows, boxRow{
				content: prefix + " " + isolateIfRTL(truncName) + badgeStyled,
			})
		}
	}
	if len(m.chats) == 0 {
		rows = append(rows, boxRow{content: styleDim.Render(trimCells("No chats yet", innerW))})
	}
	return renderAnchoredBox(rows, startRow, startCol, innerW, innerH, m.focus == FocusSidebar)
}

func (m *Model) renderMainColumnLines(startRow, startCol, totalW, totalH int) []string {
	composerH := 5
	if m.replyTarget != nil {
		composerH++
	}
	if m.mentionActive && len(m.mentionList) > 0 {
		composerH += min(4, len(m.mentionList))
	}
	if composerH > totalH-4 {
		composerH = max(3, totalH-4)
	}
	timelineH := max(4, totalH-composerH)
	tl := m.renderTimelineLines(startRow, startCol, max(10, totalW-2), max(2, timelineH-2))
	cp := m.renderComposerLines(startRow+timelineH, startCol, max(10, totalW-2), max(1, composerH-2))
	out := make([]string, 0, len(tl)+len(cp))
	out = append(out, tl...)
	out = append(out, cp...)
	return out
}

// ensureTimelineCache builds pre-wrapped, pre-styled timeline lines only when the
// message list, active chat, or pane width changes — keeping keypress renders O(viewport).
func (m *Model) ensureTimelineCache(innerW int) {
	if m.tlCacheChatJID == m.activeChatJID && m.tlCacheGen == m.msgGen && m.tlCacheWidth == innerW {
		return
	}
	m.tlCacheChatJID = m.activeChatJID
	m.tlCacheGen = m.msgGen
	m.tlCacheWidth = innerW

	if len(m.messages) == 0 {
		m.tlCacheLines = nil
		m.tlCacheSpans = nil
		return
	}

	allLines := make([]timelineLine, 0, len(m.messages)*3)
	spans := make([]lineSpan, len(m.messages))
	var lastSender string
	chat := m.activeChat()
	bodyW := max(10, innerW-3)

	for i, msg := range m.messages {
		spans[i].start = len(allLines)

		senderKey := msg.SenderJID
		if msg.IsFromMe {
			senderKey = "__me__"
		}
		if senderKey != lastSender {
			ts := time.Unix(msg.Timestamp, 0).Format("15:04")
			if msg.IsFromMe {
				plain := trimCells("You "+ts, innerW)
				styled := styleSenderMe.Render("You") + " " + styleDim.Render(ts)
				allLines = append(allLines, timelineLine{plain: plain, styled: styled, msgIdx: -1})
			} else {
				label := msg.SenderName
				if label == "" {
					label = msg.SenderJID
				}
				if !chat.IsGroup && chat.Name != "" {
					label = chat.Name
				}
				cleanLabel := trimCells(sanitizeSingleLine(label), max(6, innerW-8))
				plain := cleanLabel + " " + ts
				styled := styleSenderOther.Render(isolateIfRTL(cleanLabel)) + " " + styleDim.Render(ts)
				allLines = append(allLines, timelineLine{plain: plain, styled: styled, msgIdx: -1})
			}
			lastSender = senderKey
		}

		if msg.ReplyToID != "" {
			q := msg.ReplyToPreview
			if q == "" {
				q = msg.ReplyToID
			}
			if msg.ReplyToSenderName != "" {
				q = msg.ReplyToSenderName + ": " + q
			}
			cleanQ := trimCells(sanitizeSingleLine(q), max(6, innerW-8))
			quotePlain := "  | > " + cleanQ
			allLines = append(allLines, timelineLine{
				plain:  quotePlain,
				styled: styleQuote.Render("  | > " + isolateIfRTL(cleanQ)),
				msgIdx: -1,
			})
		}

		type bodyEntry struct {
			plain  string
			styled string
		}
		var body []bodyEntry
		if msg.MediaType != "" {
			chip := trimCells(sanitizeSingleLine(media.FormatMediaChip(msg.MediaType, msg.MediaSize, msg.MediaPath != "")), bodyW)
			body = append(body, bodyEntry{plain: chip, styled: styleMediaChip.Render(chip)})
		}
		if msg.TextBody != "" {
			wrapped := wrapToCellWidth(msg.TextBody, bodyW)
			for _, wl := range wrapped {
				body = append(body, bodyEntry{plain: wl, styled: isolateIfRTL(wl)})
			}
		}
		if len(body) == 0 {
			body = append(body, bodyEntry{plain: "(empty)", styled: styleDim.Render("(empty)")})
		}

		// Append ticks and reaction summary on the final line of this message.
		suffixPlain := ""
		suffixStyled := ""
		if msg.IsFromMe {
			ticks := formatTicks(msg.Status)
			suffixPlain += " " + ticks
			if msg.Status == "read" {
				suffixStyled += " " + styleReadTicks.Render(ticks)
			} else {
				suffixStyled += " " + styleDim.Render(ticks)
			}
		}
		if rx := formatReactionSummary(msg.Reactions); rx != "" {
			cleanRx := sanitizeSingleLine(rx)
			suffixPlain += "  [" + cleanRx + "]"
			suffixStyled += "  [" + cleanRx + "]"
		}
		if suffixPlain != "" {
			last := len(body) - 1
			if safeCellWidth(body[last].plain)+safeCellWidth(suffixPlain) <= bodyW {
				body[last].plain += suffixPlain
				body[last].styled += suffixStyled
			} else {
				tp := strings.TrimLeft(suffixPlain, " ")
				ts := strings.TrimLeft(suffixStyled, " ")
				body = append(body, bodyEntry{plain: tp, styled: ts})
			}
		}

		for li, be := range body {
			allLines = append(allLines, timelineLine{
				plain:       be.plain,
				styled:      be.styled,
				msgIdx:      i,
				isBodyLine:  true,
				isFirstBody: li == 0,
			})
		}

		spans[i].end = len(allLines) - 1
	}

	m.tlCacheLines = allLines
	m.tlCacheSpans = spans
}

func (m *Model) renderTimelineLines(startRow, startCol, innerW, innerH int) []string {
	if len(m.messages) == 0 {
		return renderAnchoredBox([]boxRow{{content: styleDim.Render(trimCells("No messages in this chat.", innerW))}}, startRow, startCol, innerW, innerH, m.focus == FocusTimeline)
	}

	m.ensureTimelineCache(innerW)
	allLines := m.tlCacheLines
	spans := m.tlCacheSpans
	if len(allLines) == 0 || len(spans) == 0 {
		return renderAnchoredBox([]boxRow{{content: styleDim.Render(trimCells("No messages in this chat.", innerW))}}, startRow, startCol, innerW, innerH, m.focus == FocusTimeline)
	}

	sel := m.selectedMsg
	if sel < 0 {
		sel = 0
	}
	if sel >= len(spans) {
		sel = len(spans) - 1
	}
	span := spans[sel]

	if span.end-span.start+1 > innerH {
		if sel == len(spans)-1 {
			m.timelineScroll = span.end - innerH + 1
		} else if m.timelineScroll < span.start || m.timelineScroll > span.end {
			m.timelineScroll = span.start
		}
	} else {
		if span.start < m.timelineScroll {
			m.timelineScroll = span.start
		}
		if span.end >= m.timelineScroll+innerH {
			m.timelineScroll = span.end - innerH + 1
		}
	}
	if maxScroll := max(0, len(allLines)-innerH); m.timelineScroll > maxScroll {
		m.timelineScroll = maxScroll
	}
	if m.timelineScroll < 0 {
		m.timelineScroll = 0
	}

	end := min(len(allLines), m.timelineScroll+innerH)
	visible := make([]boxRow, 0, innerH)
	highlightSel := m.focus == FocusTimeline
	for idx := m.timelineScroll; idx < end; idx++ {
		tl := allLines[idx]
		if !tl.isBodyLine {
			visible = append(visible, boxRow{content: tl.styled})
			continue
		}
		if highlightSel && tl.msgIdx == sel {
			prefix := "  "
			if tl.isFirstBody {
				prefix = "> "
			}
			visible = append(visible, boxRow{
				content: isolateIfRTL(trimCells(prefix+tl.plain, innerW)),
				bgANSI:  styleSelectedBG,
			})
		} else {
			visible = append(visible, boxRow{content: "  " + tl.styled})
		}
	}
	return renderAnchoredBox(visible, startRow, startCol, innerW, innerH, m.focus == FocusTimeline)
}

func (m *Model) renderComposerLines(startRow, startCol, innerW, innerH int) []string {
	rows := make([]boxRow, 0, innerH)
	if m.replyTarget != nil {
		who := m.replyTarget.SenderName
		if who == "" {
			who = m.replyTarget.SenderJID
		}
		banner := fmt.Sprintf("Replying to %s: %s  [Esc]", sanitizeSingleLine(who), sanitizeSingleLine(m.replyTarget.TextBody))
		rows = append(rows, boxRow{
			content: " " + isolateIfRTL(trimCells(banner, max(6, innerW-2))),
			bgANSI:  styleReplyBG,
		})
	}
	if m.mentionActive && len(m.mentionList) > 0 {
		limit := min(4, len(m.mentionList))
		for i := 0; i < limit; i++ {
			p := m.mentionList[i]
			row := trimCells("@"+sanitizeSingleLine(p.DisplayName), max(6, innerW-2))
			if i == m.mentionIdx {
				rows = append(rows, boxRow{content: "> " + isolateIfRTL(row), bgANSI: styleSelectedBG})
			} else {
				rows = append(rows, boxRow{content: "  " + isolateIfRTL(row)})
			}
		}
	}

	availLines := max(1, innerH-len(rows))
	if m.focus != FocusComposer && m.composer == "" {
		rows = append(rows, boxRow{content: styleDim.Render(trimCells("Press 'i' or Tab to compose a message...", innerW))})
	} else {
		r := []rune(m.composer)
		m.clampComposerCursor()
		var display string
		if m.focus == FocusComposer {
			display = "> " + string(r[:m.composerCursor]) + "|" + string(r[m.composerCursor:])
		} else {
			display = "> " + m.composer
		}
		wrapped := wrapToCellWidth(display, max(6, innerW))
		if len(wrapped) > availLines {
			wrapped = wrapped[len(wrapped)-availLines:]
		}
		for _, wl := range wrapped {
			rows = append(rows, boxRow{content: isolateIfRTL(wl)})
		}
	}
	if len(rows) > innerH {
		rows = rows[:innerH]
	}
	return renderAnchoredBox(rows, startRow, startCol, innerW, innerH, m.focus == FocusComposer)
}

func (m *Model) renderOverlay(bodyH int) string {
	boxW := min(72, max(36, m.width-10))
	innerW := max(10, boxW-6)
	var content string
	switch m.overlay {
	case OverlayQuickJump:
		cands := m.filteredJumpChats()
		var lines []string
		lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Quick Jump (Chats & Contacts)"))
		lines = append(lines, trimCells("> "+sanitizeSingleLine(m.jumpQuery)+"|", innerW))
		lines = append(lines, "")
		maxItems := max(1, min(12, bodyH-8))
		start := 0
		if m.jumpIdx >= maxItems {
			start = m.jumpIdx - maxItems + 1
		}
		for i := start; i < len(cands) && i < start+maxItems; i++ {
			c := cands[i]
			label := c.Name
			if label == "" {
				label = c.JID
			}
			label = trimCells(sanitizeSingleLine(label), max(6, innerW-2))
			if i == m.jumpIdx {
				lines = append(lines, styleSelectedBG+"> "+isolateIfRTL(label)+ansiReset)
			} else {
				lines = append(lines, "  "+isolateIfRTL(label))
			}
		}
		if len(cands) == 0 {
			lines = append(lines, styleDim.Render("No matching chats"))
		}
		content = strings.Join(lines, "\n")

	case OverlaySearch:
		var lines []string
		lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Global FTS5 Message Search"))
		lines = append(lines, trimCells("> "+sanitizeSingleLine(m.searchQuery)+"|", innerW))
		lines = append(lines, "")
		maxItems := max(1, min(12, bodyH-8))
		start := 0
		if m.searchIdx >= maxItems {
			start = m.searchIdx - maxItems + 1
		}
		for i := start; i < len(m.searchResults) && i < start+maxItems; i++ {
			hit := m.searchResults[i]
			chat := hit.ChatName
			if chat == "" {
				chat = hit.ChatJID
			}
			row := trimCells(sanitizeSingleLine(chat)+": "+sanitizeSingleLine(hit.Snippet), max(6, innerW-2))
			if i == m.searchIdx {
				lines = append(lines, styleSelectedBG+"> "+isolateIfRTL(row)+ansiReset)
			} else {
				lines = append(lines, "  "+isolateIfRTL(row))
			}
		}
		if m.searchQuery != "" && len(m.searchResults) == 0 {
			lines = append(lines, styleDim.Render("No search matches"))
		}
		content = strings.Join(lines, "\n")

	case OverlayReact:
		var items []string
		for i, e := range quickEmojis {
			if i == m.reactIdx {
				items = append(items, styleSelectedBG+" "+e+" "+ansiReset)
			} else {
				items = append(items, " "+e+" ")
			}
		}
		content = lipgloss.NewStyle().Bold(true).Render("React to Message") + "\n\n" + strings.Join(items, " ")
	}
	box := styleOverlayBox.Width(boxW).MaxWidth(m.width).MaxHeight(bodyH).Render(content)
	return lipgloss.Place(m.width, bodyH, lipgloss.Center, lipgloss.Center, box)
}
