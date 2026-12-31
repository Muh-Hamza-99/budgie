package tui

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

const (
	ansiReset        = "\x1b[0m"
	ansiBorderNormal = "\x1b[38;5;240m"
	ansiBorderFocus  = "\x1b[38;5;42m"
	ansiEraseRight   = "\x1b[K"
	ansiNoWrap       = "\x1b[?7l"
	ansiWrap         = "\x1b[?7h"
	bidiLRI          = "\u2066"
	bidiPDI          = "\u2069"
)

func moveTo(row, col int) string {
	return "\x1b[" + strconv.Itoa(row) + ";" + strconv.Itoa(col) + "H"
}

// safeCellWidth returns the conservative terminal cell width of plain or ANSI-styled text:
// max(uniseg grapheme width, x/ansi wcwidth). This guarantees neither Bubble Tea's
// standardRenderer (which truncates by ansi.StringWidth) nor any terminal emulator
// (macOS Terminal.app, iTerm2, Ghostty, Kitty, tmux) can overflow or wrap a row.
func safeCellWidth(s string) int {
	if s == "" {
		return 0
	}
	if strings.ContainsRune(s, '\x1b') {
		s = ansi.Strip(s)
	}
	uw := uniseg.StringWidth(s)
	aw := ansi.StringWidth(s)
	if aw > uw {
		return aw
	}
	return uw
}

// isBiDiControl returns true for explicit Unicode directional control characters
// that can corrupt box borders across a terminal line.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x200E || r == 0x200F: // LRM, RLM
		return true
	case r == 0x061C: // ALM
		return true
	case r >= 0x202A && r <= 0x202E: // LRE, RLE, PDF, LRO, RLO
		return true
	case r >= 0x2066 && r <= 0x2069: // LRI, RLI, FSI, PDI
		return true
	default:
		return false
	}
}

func isRTLRune(r rune) bool {
	return (r >= 0x0590 && r <= 0x08FF) ||
		(r >= 0xFB1D && r <= 0xFDFF) ||
		(r >= 0xFE70 && r <= 0xFEFF)
}

func containsRTL(s string) bool {
	for _, r := range s {
		if isRTLRune(r) {
			return true
		}
	}
	return false
}

// isolateIfRTL wraps a single line containing Arabic/Hebrew/RTL text in LRI..PDI
// so terminal BiDi engines cannot reorder adjacent box borders (│).
func isolateIfRTL(s string) string {
	if !containsRTL(s) {
		return s
	}
	return bidiLRI + s + bidiPDI
}

// sanitizeSingleLine strips ANSI escapes, newlines, tabs, C0/C1 controls, and BiDi overrides.
func sanitizeSingleLine(s string) string {
	if s == "" {
		return ""
	}
	if strings.ContainsRune(s, '\x1b') {
		s = ansi.Strip(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			continue
		case isBiDiControl(r):
			continue
		case r == unicode.ReplacementChar:
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitizeMultiline strips ANSI escapes, C0/C1 controls (except \n), and BiDi overrides.
func sanitizeMultiline(s string) string {
	if s == "" {
		return ""
	}
	if strings.ContainsRune(s, '\x1b') {
		s = ansi.Strip(s)
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("  ")
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			continue
		case isBiDiControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// trimCells truncates plain text to at most maxCells terminal cells on grapheme boundaries.
// Appends "…" when truncated and maxCells > 1.
func trimCells(s string, maxCells int) string {
	if maxCells <= 0 || s == "" {
		return ""
	}
	if safeCellWidth(s) <= maxCells {
		return s
	}
	if maxCells == 1 {
		g := uniseg.NewGraphemes(s)
		if g.Next() && safeCellWidth(g.Str()) <= 1 {
			return g.Str()
		}
		return "…"
	}
	budget := maxCells - 1 // reserve 1 cell for "…"
	var b strings.Builder
	used := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		cluster := g.Str()
		cw := safeCellWidth(cluster)
		if used+cw > budget {
			break
		}
		b.WriteString(cluster)
		used += cw
	}
	b.WriteString("…")
	return b.String()
}

// wrapToCellWidth wraps plain multi-line text onto lines of at most maxCells visual cells,
// respecting Unicode grapheme clusters (ZWJ emojis, combining marks, skin tones) and preferring
// spaces when breaking long lines.
func wrapToCellWidth(s string, maxCells int) []string {
	if maxCells <= 0 {
		return []string{""}
	}
	clean := sanitizeMultiline(s)
	rawLines := strings.Split(clean, "\n")
	out := make([]string, 0, len(rawLines))
	for _, rl := range rawLines {
		if rl == "" {
			out = append(out, "")
			continue
		}
		if safeCellWidth(rl) <= maxCells {
			out = append(out, rl)
			continue
		}
		out = append(out, wrapSingleParagraph(rl, maxCells)...)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func wrapSingleParagraph(line string, maxCells int) []string {
	type cluster struct {
		str string
		w   int
	}
	var clusters []cluster
	g := uniseg.NewGraphemes(line)
	for g.Next() {
		s := g.Str()
		w := safeCellWidth(s)
		if w > maxCells {
			continue
		}
		clusters = append(clusters, cluster{str: s, w: w})
	}
	if len(clusters) == 0 {
		return []string{""}
	}

	var result []string
	var cur strings.Builder
	curW := 0
	lastSpaceByte := -1

	for i := 0; i < len(clusters); i++ {
		c := clusters[i]
		if curW+c.w > maxCells && curW > 0 {
			if lastSpaceByte > 0 {
				s := cur.String()
				result = append(result, strings.TrimRight(s[:lastSpaceByte], " "))
				rem := strings.TrimLeft(s[lastSpaceByte:], " ")
				cur.Reset()
				cur.WriteString(rem)
				curW = safeCellWidth(rem)
				lastSpaceByte = -1
				if curW+c.w > maxCells && curW > 0 {
					result = append(result, cur.String())
					cur.Reset()
					curW = 0
				}
			} else {
				result = append(result, cur.String())
				cur.Reset()
				curW = 0
				lastSpaceByte = -1
			}
		}
		if curW == 0 && c.str == " " {
			continue
		}
		if c.str == " " {
			lastSpaceByte = cur.Len()
		}
		cur.WriteString(c.str)
		curW += c.w
	}
	if cur.Len() > 0 || len(result) == 0 {
		result = append(result, cur.String())
	}
	return result
}

// boxRow holds one inner row of a pane: either a normal styled line or a full-width
// highlighted line (filled with bgANSI all the way to the right border using EL).
type boxRow struct {
	content string
	bgANSI  string // optional full-row background SGR (e.g. selected row or reply banner)
}

// renderAnchoredBox renders a bordered pane of exact outer dimensions (innerW+2) x (innerH+2)
// starting at 1-indexed terminal coordinates (startRow, startCol).
// Every left border (│) and right border (│) is positioned with explicit ANSI CUP coordinates,
// making border drift and cross-pane overflow physically impossible on any terminal.
func renderAnchoredBox(rows []boxRow, startRow, startCol, innerW, innerH int, focused bool) []string {
	if innerW < 1 {
		innerW = 1
	}
	if innerH < 1 {
		innerH = 1
	}
	bc := ansiBorderNormal
	if focused {
		bc = ansiBorderFocus
	}
	rightCol := startCol + innerW + 1
	horiz := strings.Repeat("─", innerW)

	out := make([]string, innerH+2)
	out[0] = moveTo(startRow, startCol) + bc + "╭" + horiz + "╮" + ansiReset
	for i := 0; i < innerH; i++ {
		r := startRow + 1 + i
		var br boxRow
		if i < len(rows) {
			br = rows[i]
		}
		content := br.content
		if safeCellWidth(content) > innerW {
			plain := trimCells(sanitizeSingleLine(content), innerW)
			content = isolateIfRTL(plain)
		}

		var b strings.Builder
		b.WriteString(moveTo(r, startCol))
		b.WriteString(bc)
		b.WriteString("│")
		b.WriteString(ansiReset)
		if br.bgANSI != "" {
			b.WriteString(br.bgANSI)
			b.WriteString(content)
			b.WriteString(ansiEraseRight)
			b.WriteString(ansiReset)
		} else {
			b.WriteString(content)
			b.WriteString(ansiReset)
			b.WriteString(ansiEraseRight)
		}
		b.WriteString(moveTo(r, rightCol))
		b.WriteString(bc)
		b.WriteString("│")
		b.WriteString(ansiReset)
		out[i+1] = b.String()
	}
	out[innerH+1] = moveTo(startRow+innerH+1, startCol) + bc + "╰" + horiz + "╯" + ansiReset
	return out
}

// wrapAnchoredLine locks a rendered terminal line to exact 1-indexed row `row` with
// DECAWM auto-wrap disabled during the write so Bubble Tea's line-diff renderer can
// NEVER drift vertically or scroll the alt-screen buffer.
func wrapAnchoredLine(row int, content string) string {
	return moveTo(row, 1) + ansiNoWrap + content + ansiReset + ansiWrap
}
