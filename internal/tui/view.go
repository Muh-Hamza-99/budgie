package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"budgie/internal/media"
)

var (
	styleHeader      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("236")).Padding(0, 1)
	styleFooter      = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Background(lipgloss.Color("235")).Padding(0, 1)
	stylePane        = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240"))
	stylePaneFocused = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("42"))
	styleSelectedRow = lipgloss.NewStyle().Background(lipgloss.Color("237")).Foreground(lipgloss.Color("15")).Bold(true)
	styleUnreadBadge = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	styleDim         = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleSenderMe    = lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true)
	styleSenderOther = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	styleQuote       = lipgloss.NewStyle().Foreground(lipgloss.Color("246"))
	styleMediaChip   = lipgloss.NewStyle().Foreground(lipgloss.Color("117")).Italic(true)
	styleOverlayBox  = lipgloss.NewStyle().Border(lipgloss.DoubleBorder()).BorderForeground(lipgloss.Color("42")).Padding(1, 2)
	styleReadTicks   = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
	styleReplyBanner = lipgloss.NewStyle().Foreground(lipgloss.Color("222")).Background(lipgloss.Color("236")).Padding(0, 1)
)

func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return "Loading Budgie..."
	}

	header := m.renderHeader()
	footer := m.renderFooter()
	bodyH := max(6, m.height-2)

	var body string
	if m.overlay != OverlayNone {
		body = m.renderOverlay(bodyH)
	} else {
		narrow := m.width < NarrowThreshold
		if narrow && m.sidebarOverlay {
			body = m.renderSidebar(max(10, m.width-2), max(2, bodyH-2))
		} else if narrow {
			body = m.renderMainColumn(m.width, bodyH)
		} else {
			sideW := max(24, int(float64(m.width)*0.28))
			if sideW > m.width-30 {
				sideW = max(16, m.width/3)
			}
			mainW := max(20, m.width-sideW)
			sb := m.renderSidebar(max(10, sideW-2), max(2, bodyH-2))
			mc := m.renderMainColumn(mainW, bodyH)
			body = lipgloss.JoinHorizontal(lipgloss.Top, sb, mc)
		}
	}

	out := lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
	return clampTotalLines(out, m.height)
}

func (m *Model) renderHeader() string {
	connBadge := "● offline"
	if m.status.Connected {
		connBadge = "● online"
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
		typing = "  (typing…)"
	}
	line := trimCells(fmt.Sprintf("Budgie  %s  │  %s%s", connBadge, title, typing), max(10, m.width-2))
	return styleHeader.Width(m.width).MaxWidth(m.width).MaxHeight(1).Render(line)
}

func (m *Model) renderFooter() string {
	hint := "Tab/h/l:focus  j/k:nav  /:jump  Ctrl+F:search  r:reply  e:react  y:yank  o:open  Enter:send  Alt+Enter:newline  q:quit"
	if m.notice != "" {
		hint = m.notice + "  │  " + hint
	}
	return styleFooter.Width(m.width).MaxWidth(m.width).MaxHeight(1).Render(trimCells(hint, max(10, m.width-2)))
}

func (m *Model) renderSidebar(innerW, innerH int) string {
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
	lines := make([]string, 0, innerH)
	lines = append(lines, lipgloss.NewStyle().Bold(true).Render(trimCells(title, innerW)))

	for i := m.sidebarScroll; i < len(m.chats) && len(lines) < innerH; i++ {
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
			badgePlain = " …"
			badgeStyled = " …"
		} else if c.UnreadCount > 0 {
			badgePlain = fmt.Sprintf(" (%d)", c.UnreadCount)
			badgeStyled = " " + styleUnreadBadge.Render(fmt.Sprintf("(%d)", c.UnreadCount))
		}

		// Compute exact visual cell budget so row NEVER wraps onto a second line.
		nameBudget := max(4, innerW-2-ansi.StringWidth(badgePlain))
		cleanName := sanitizeSingleLine(name)
		truncName := trimCells(cleanName, nameBudget)

		var row string
		if i == m.selectedChat {
			row = styleSelectedRow.Width(innerW).MaxWidth(innerW).MaxHeight(1).Render(
				trimCells(prefix+" "+truncName+badgePlain, innerW),
			)
		} else {
			row = ansi.Truncate(prefix+" "+truncName+badgeStyled, innerW, "…")
		}
		lines = append(lines, row)
	}
	if len(m.chats) == 0 {
		lines = append(lines, styleDim.Render(trimCells("No chats yet", innerW)))
	}
	for len(lines) < innerH {
		lines = append(lines, "")
	}

	box := stylePane
	if m.focus == FocusSidebar {
		box = stylePaneFocused
	}
	return box.Width(innerW).MaxWidth(innerW + 2).Height(innerH).MaxHeight(innerH + 2).Render(strings.Join(lines[:innerH], "\n"))
}

func (m *Model) renderMainColumn(totalW, totalH int) string {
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
	tl := m.renderTimeline(max(10, totalW-2), max(2, timelineH-2))
	cp := m.renderComposer(max(10, totalW-2), max(1, composerH-2))
	return lipgloss.JoinVertical(lipgloss.Left, tl, cp)
}

func (m *Model) renderTimeline(innerW, innerH int) string {
	box := stylePane
	if m.focus == FocusTimeline {
		box = stylePaneFocused
	}
	if len(m.messages) == 0 {
		return box.Width(innerW).MaxWidth(innerW + 2).Height(innerH).MaxHeight(innerH + 2).Render(
			styleDim.Render(trimCells("No messages in this chat.", innerW)),
		)
	}

	type lineSpan struct {
		start int
		end   int
	}
	var allLines []string
	spans := make([]lineSpan, len(m.messages))
	var lastSender string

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
				hdr := styleSenderMe.Render("You") + " " + styleDim.Render(ts)
				allLines = append(allLines, ansi.Truncate(hdr, innerW, "…"))
			} else {
				label := msg.SenderJID
				if !m.activeChat().IsGroup && m.activeChat().Name != "" {
					label = m.activeChat().Name
				}
				hdr := styleSenderOther.Render(trimCells(sanitizeSingleLine(label), max(6, innerW-8))) + " " + styleDim.Render(ts)
				allLines = append(allLines, ansi.Truncate(hdr, innerW, "…"))
			}
			lastSender = senderKey
		}

		if msg.ReplyToID != "" {
			q := msg.ReplyToPreview
			if q == "" {
				q = msg.ReplyToID
			}
			quoteLine := "  │ ↪ " + trimCells(sanitizeSingleLine(q), max(6, innerW-8))
			allLines = append(allLines, styleQuote.Render(quoteLine))
		}

		var contentLines []string
		if msg.MediaType != "" {
			chip := media.FormatMediaChip(msg.MediaType, msg.MediaSize, msg.MediaPath != "")
			contentLines = append(contentLines, styleMediaChip.Render(trimCells(chip, bodyW)))
		}
		if msg.TextBody != "" {
			wrapped := wrapToCellWidth(msg.TextBody, bodyW)
			contentLines = append(contentLines, wrapped...)
		}
		if len(contentLines) == 0 {
			contentLines = append(contentLines, styleDim.Render("(empty)"))
		}

		// Append ticks and reaction summary on the final line of this message.
		suffix := ""
		if msg.IsFromMe {
			ticks := formatTicks(msg.Status)
			if msg.Status == "read" {
				suffix += " " + styleReadTicks.Render(ticks)
			} else {
				suffix += " " + styleDim.Render(ticks)
			}
		}
		if rx := formatReactionSummary(msg.Reactions); rx != "" {
			suffix += "  [" + rx + "]"
		}
		if suffix != "" {
			last := len(contentLines) - 1
			if ansi.StringWidth(contentLines[last])+ansi.StringWidth(suffix) <= bodyW {
				contentLines[last] += suffix
			} else {
				contentLines = append(contentLines, strings.TrimLeft(suffix, " "))
			}
		}

		isSelected := i == m.selectedMsg && m.focus == FocusTimeline
		for li, cl := range contentLines {
			prefix := "  "
			if isSelected && li == 0 {
				prefix = "▸ "
			}
			full := ansi.Truncate(prefix+cl, innerW, "…")
			if isSelected {
				// Strip inner ANSI when highlighting so selected row renders cleanly on 1 line.
				plain := ansi.Strip(prefix + cl)
				full = styleSelectedRow.Width(innerW).MaxWidth(innerW).MaxHeight(1).Render(trimCells(plain, innerW))
			}
			allLines = append(allLines, full)
		}

		spans[i].end = len(allLines) - 1
	}

	// Keep selected message cleanly inside [timelineScroll, timelineScroll+innerH).
	sel := m.selectedMsg
	if sel < 0 {
		sel = 0
	}
	if sel >= len(spans) {
		sel = len(spans) - 1
	}
	span := spans[sel]

	if span.start < m.timelineScroll {
		m.timelineScroll = span.start
	}
	if span.end >= m.timelineScroll+innerH {
		m.timelineScroll = span.end - innerH + 1
	}
	if maxScroll := max(0, len(allLines)-innerH); m.timelineScroll > maxScroll {
		m.timelineScroll = maxScroll
	}
	if m.timelineScroll < 0 {
		m.timelineScroll = 0
	}

	end := min(len(allLines), m.timelineScroll+innerH)
	visible := make([]string, 0, innerH)
	visible = append(visible, allLines[m.timelineScroll:end]...)
	for len(visible) < innerH {
		visible = append(visible, "")
	}

	return box.Width(innerW).MaxWidth(innerW + 2).Height(innerH).MaxHeight(innerH + 2).Render(strings.Join(visible[:innerH], "\n"))
}

func (m *Model) renderComposer(innerW, innerH int) string {
	var parts []string
	if m.replyTarget != nil {
		banner := fmt.Sprintf("Replying to %s: %s  [Esc]", sanitizeSingleLine(m.replyTarget.SenderJID), sanitizeSingleLine(m.replyTarget.TextBody))
		parts = append(parts, styleReplyBanner.Width(innerW).MaxWidth(innerW).MaxHeight(1).Render(trimCells(banner, max(6, innerW-2))))
	}
	if m.mentionActive && len(m.mentionList) > 0 {
		limit := min(4, len(m.mentionList))
		for i := 0; i < limit; i++ {
			p := m.mentionList[i]
			row := trimCells("@"+sanitizeSingleLine(p.DisplayName), max(6, innerW-2))
			if i == m.mentionIdx {
				row = styleSelectedRow.Width(innerW).MaxWidth(innerW).MaxHeight(1).Render("▸ " + row)
			} else {
				row = "  " + row
			}
			parts = append(parts, row)
		}
	}

	// Wrap/clamp composer input lines so multi-line or long drafts never overflow innerH.
	availLines := max(1, innerH-len(parts))
	if m.focus != FocusComposer && m.composer == "" {
		parts = append(parts, styleDim.Render(trimCells("Press 'i' or Tab to compose a message...", innerW)))
	} else {
		raw := "> " + m.composer
		if m.focus == FocusComposer {
			raw += "▌"
		}
		wrapped := wrapToCellWidth(raw, max(6, innerW))
		if len(wrapped) > availLines {
			wrapped = wrapped[len(wrapped)-availLines:]
		}
		parts = append(parts, wrapped...)
	}

	for len(parts) < innerH {
		parts = append(parts, "")
	}
	if len(parts) > innerH {
		parts = parts[:innerH]
	}

	box := stylePane
	if m.focus == FocusComposer {
		box = stylePaneFocused
	}
	return box.Width(innerW).MaxWidth(innerW + 2).Height(innerH).MaxHeight(innerH + 2).Render(strings.Join(parts, "\n"))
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
		lines = append(lines, trimCells("> "+m.jumpQuery+"▌", innerW))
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
				lines = append(lines, styleSelectedRow.Width(innerW).MaxWidth(innerW).MaxHeight(1).Render("▸ "+label))
			} else {
				lines = append(lines, "  "+label)
			}
		}
		if len(cands) == 0 {
			lines = append(lines, styleDim.Render("No matching chats"))
		}
		content = strings.Join(lines, "\n")

	case OverlaySearch:
		var lines []string
		lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Global FTS5 Message Search"))
		lines = append(lines, trimCells("> "+m.searchQuery+"▌", innerW))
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
				lines = append(lines, styleSelectedRow.Width(innerW).MaxWidth(innerW).MaxHeight(1).Render("▸ "+row))
			} else {
				lines = append(lines, "  "+row)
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
				items = append(items, styleSelectedRow.Render(" "+e+" "))
			} else {
				items = append(items, " "+e+" ")
			}
		}
		content = lipgloss.NewStyle().Bold(true).Render("React to Message") + "\n\n" + strings.Join(items, " ")
	}
	box := styleOverlayBox.Width(boxW).MaxWidth(m.width).MaxHeight(bodyH).Render(content)
	return lipgloss.Place(m.width, bodyH, lipgloss.Center, lipgloss.Center, box)
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return s
}

func trimCells(s string, maxCells int) string {
	if maxCells <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= maxCells {
		return s
	}
	if maxCells == 1 {
		return ansi.Truncate(s, 1, "")
	}
	return ansi.Truncate(s, maxCells, "…")
}

func wrapToCellWidth(s string, maxCells int) []string {
	if maxCells <= 0 {
		return []string{""}
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\t", "  ")
	wrapped := ansi.Hardwrap(s, maxCells, true)
	lines := strings.Split(wrapped, "\n")
	for i, l := range lines {
		if ansi.StringWidth(l) > maxCells {
			lines[i] = ansi.Truncate(l, maxCells, "")
		}
	}
	return lines
}

func clampTotalLines(s string, maxLines int) string {
	if maxLines <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	return strings.Join(lines, "\n")
}
