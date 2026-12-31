package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"budgie/internal/media"
)

var (
	styleHeader       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("236")).Padding(0, 1)
	styleFooter       = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Background(lipgloss.Color("235")).Padding(0, 1)
	stylePane         = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240"))
	stylePaneFocused  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("42"))
	styleSelectedRow  = lipgloss.NewStyle().Background(lipgloss.Color("237")).Foreground(lipgloss.Color("15")).Bold(true)
	styleUnreadBadge  = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	styleDim          = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleSenderMe     = lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true)
	styleSenderOther  = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	styleQuote        = lipgloss.NewStyle().Foreground(lipgloss.Color("246")).BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(lipgloss.Color("42")).PaddingLeft(1)
	styleMediaChip    = lipgloss.NewStyle().Foreground(lipgloss.Color("117")).Italic(true)
	styleOverlayBox   = lipgloss.NewStyle().Border(lipgloss.DoubleBorder()).BorderForeground(lipgloss.Color("42")).Padding(1, 2)
	styleReadTicks    = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
	styleReplyBanner  = lipgloss.NewStyle().Foreground(lipgloss.Color("222")).Background(lipgloss.Color("236")).Padding(0, 1)
)

func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return "Loading Budgie..."
	}

	header := m.renderHeader()
	footer := m.renderFooter()
	bodyH := max(6, m.height-2)

	if m.overlay != OverlayNone {
		return lipgloss.JoinVertical(lipgloss.Left, header, m.renderOverlay(bodyH), footer)
	}

	narrow := m.width < NarrowThreshold
	if narrow && m.sidebarOverlay {
		sb := m.renderSidebar(m.width-2, bodyH-2)
		return lipgloss.JoinVertical(lipgloss.Left, header, sb, footer)
	}

	var mainBody string
	if narrow {
		mainBody = m.renderMainColumn(m.width, bodyH)
	} else {
		sideW := max(24, int(float64(m.width)*0.28))
		mainW := max(30, m.width-sideW)
		sb := m.renderSidebar(sideW-2, bodyH-2)
		mc := m.renderMainColumn(mainW, bodyH)
		mainBody = lipgloss.JoinHorizontal(lipgloss.Top, sb, mc)
	}

	return lipgloss.JoinVertical(lipgloss.Left, header, mainBody, footer)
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
	line := fmt.Sprintf("Budgie  %s  │  %s%s", connBadge, title, typing)
	return styleHeader.Width(m.width).Render(line)
}

func (m *Model) renderFooter() string {
	hint := "Tab/h/l:focus  j/k:nav  /:jump  Ctrl+F:search  r:reply  e:react  y:yank  o:open  Enter:send  Alt+Enter:newline  q:quit"
	if m.notice != "" {
		hint = m.notice + "  │  " + hint
	}
	return styleFooter.Width(m.width).Render(trimWidth(hint, max(10, m.width-2)))
}

func (m *Model) renderSidebar(innerW, innerH int) string {
	var lines []string
	lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Chats"))
	maxRows := max(1, innerH-1)
	start := 0
	if m.selectedChat >= maxRows {
		start = m.selectedChat - maxRows + 1
	}
	for i := start; i < len(m.chats) && len(lines) < innerH; i++ {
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
		suffix := ""
		if m.isTyping(c.JID) {
			suffix = " …"
		} else if c.UnreadCount > 0 {
			suffix = " " + styleUnreadBadge.Render(fmt.Sprintf("(%d)", c.UnreadCount))
		}
		row := fmt.Sprintf("%s %s%s", prefix, trimWidth(name, max(8, innerW-8)), suffix)
		if i == m.selectedChat {
			row = styleSelectedRow.Width(innerW).Render(row)
		}
		lines = append(lines, row)
	}
	if len(m.chats) == 0 {
		lines = append(lines, styleDim.Render("No chats yet"))
	}
	box := stylePane
	if m.focus == FocusSidebar {
		box = stylePaneFocused
	}
	return box.Width(innerW).Height(innerH).Render(strings.Join(lines, "\n"))
}

func (m *Model) renderMainColumn(totalW, totalH int) string {
	composerH := 5
	if m.replyTarget != nil {
		composerH++
	}
	if m.mentionActive && len(m.mentionList) > 0 {
		composerH += min(4, len(m.mentionList))
	}
	timelineH := max(4, totalH-composerH)
	tl := m.renderTimeline(totalW-2, timelineH-2)
	cp := m.renderComposer(totalW-2, composerH-2)
	return lipgloss.JoinVertical(lipgloss.Left, tl, cp)
}

func (m *Model) renderTimeline(innerW, innerH int) string {
	if len(m.messages) == 0 {
		box := stylePane
		if m.focus == FocusTimeline {
			box = stylePaneFocused
		}
		return box.Width(innerW).Height(innerH).Render(styleDim.Render("No messages in this chat."))
	}

	var rendered []string
	var lastSender string
	for i, msg := range m.messages {
		var block []string
		senderKey := msg.SenderJID
		if msg.IsFromMe {
			senderKey = "__me__"
		}
		if senderKey != lastSender {
			ts := time.Unix(msg.Timestamp, 0).Format("15:04")
			if msg.IsFromMe {
				block = append(block, styleSenderMe.Render("You")+" "+styleDim.Render(ts))
			} else {
				label := msg.SenderJID
				if !m.activeChat().IsGroup && m.activeChat().Name != "" {
					label = m.activeChat().Name
				}
				block = append(block, styleSenderOther.Render(label)+" "+styleDim.Render(ts))
			}
			lastSender = senderKey
		}

		if msg.ReplyToID != "" {
			q := msg.ReplyToPreview
			if q == "" {
				q = msg.ReplyToID
			}
			block = append(block, styleQuote.Render("↪ "+trimWidth(q, max(10, innerW-6))))
		}

		body := msg.TextBody
		if msg.MediaType != "" {
			chip := styleMediaChip.Render(media.FormatMediaChip(msg.MediaType, msg.MediaSize, msg.MediaPath != ""))
			if body != "" {
				body = chip + "\n" + body
			} else {
				body = chip
			}
		}
		if msg.IsFromMe {
			ticks := formatTicks(msg.Status)
			if msg.Status == "read" {
				ticks = styleReadTicks.Render(ticks)
			} else {
				ticks = styleDim.Render(ticks)
			}
			body += " " + ticks
		}
		if rx := formatReactionSummary(msg.Reactions); rx != "" {
			body += "  [" + rx + "]"
		}

		line := body
		if i == m.selectedMsg && m.focus == FocusTimeline {
			line = styleSelectedRow.Render("▸ " + line)
		} else {
			line = "  " + line
		}
		block = append(block, line)
		rendered = append(rendered, strings.Join(block, "\n"))
	}

	if m.inlinePreview != "" {
		rendered = append(rendered, m.inlinePreview)
	}

	allLines := strings.Split(strings.Join(rendered, "\n"), "\n")
	if len(allLines) > innerH {
		allLines = allLines[len(allLines)-innerH:]
	}

	box := stylePane
	if m.focus == FocusTimeline {
		box = stylePaneFocused
	}
	return box.Width(innerW).Height(innerH).Render(strings.Join(allLines, "\n"))
}

func (m *Model) renderComposer(innerW, innerH int) string {
	var parts []string
	if m.replyTarget != nil {
		parts = append(parts, styleReplyBanner.Width(innerW).Render(
			fmt.Sprintf("Replying to %s: %s  [Esc to cancel]", m.replyTarget.SenderJID, trimWidth(m.replyTarget.TextBody, max(10, innerW-36))),
		))
	}
	if m.mentionActive && len(m.mentionList) > 0 {
		limit := min(4, len(m.mentionList))
		for i := 0; i < limit; i++ {
			p := m.mentionList[i]
			row := "@" + p.DisplayName
			if i == m.mentionIdx {
				row = styleSelectedRow.Render("▸ " + row)
			} else {
				row = "  " + row
			}
			parts = append(parts, row)
		}
	}
	prompt := "> " + m.composer
	if m.focus == FocusComposer {
		prompt += "▌"
	} else if m.composer == "" {
		prompt = styleDim.Render("Press 'i' or Tab to compose a message...")
	}
	parts = append(parts, prompt)

	box := stylePane
	if m.focus == FocusComposer {
		box = stylePaneFocused
	}
	return box.Width(innerW).Height(innerH).Render(strings.Join(parts, "\n"))
}

func (m *Model) renderOverlay(bodyH int) string {
	boxW := min(72, max(36, m.width-10))
	var content string
	switch m.overlay {
	case OverlayQuickJump:
		cands := m.filteredJumpChats()
		var lines []string
		lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Quick Jump (Chats & Contacts)"))
		lines = append(lines, "> "+m.jumpQuery+"▌")
		lines = append(lines, "")
		for i, c := range cands {
			if i >= 12 {
				break
			}
			label := c.Name
			if label == "" {
				label = c.JID
			}
			if i == m.jumpIdx {
				lines = append(lines, styleSelectedRow.Render("▸ "+label))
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
		lines = append(lines, "> "+m.searchQuery+"▌")
		lines = append(lines, "")
		for i, hit := range m.searchResults {
			if i >= 12 {
				break
			}
			chat := hit.ChatName
			if chat == "" {
				chat = hit.ChatJID
			}
			row := fmt.Sprintf("%s: %s", chat, trimWidth(hit.Snippet, max(10, boxW-len(chat)-10)))
			if i == m.searchIdx {
				lines = append(lines, styleSelectedRow.Render("▸ "+row))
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
	box := styleOverlayBox.Width(boxW).Render(content)
	return lipgloss.Place(m.width, bodyH, lipgloss.Center, lipgloss.Center, box)
}

func trimWidth(s string, maxLen int) string {
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= maxLen {
		return string(r)
	}
	if maxLen <= 1 {
		return string(r[:max(0, maxLen)])
	}
	return string(r[:maxLen-1]) + "…"
}
