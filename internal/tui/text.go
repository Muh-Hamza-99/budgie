package tui

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

const (
	ansiReset        = "\x1b[0m"
	ansiBorderNormal = "\x1b[38;5;240m"
	ansiBorderFocus  = "\x1b[38;5;42m"
	bidiLRI          = "\u2066"
	bidiPDI          = "\u2069"
)

// graphemeWidth returns the terminal cell width of plain (or ANSI-styled) text
// using Unicode grapheme clusters (matching macOS Terminal, iTerm2, Ghostty, Kitty).
func graphemeWidth(s string) int {
	if s == "" {
		return 0
	}
	if strings.ContainsRune(s, '\x1b') {
		s = ansi.Strip(s)
	}
	return uniseg.StringWidth(s)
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
	if uniseg.StringWidth(s) <= maxCells {
		return s
	}
	if maxCells == 1 {
		g := uniseg.NewGraphemes(s)
		if g.Next() && uniseg.StringWidth(g.Str()) <= 1 {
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
		cw := uniseg.StringWidth(cluster)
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
		if uniseg.StringWidth(rl) <= maxCells {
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
		w := uniseg.StringWidth(s)
		if w > maxCells {
			// Single cluster wider than viewport: drop safely instead of overflowing.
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
	lastSpaceW := 0

	for i := 0; i < len(clusters); i++ {
		c := clusters[i]
		if curW+c.w > maxCells && curW > 0 {
			if lastSpaceByte > 0 {
				s := cur.String()
				result = append(result, strings.TrimRight(s[:lastSpaceByte], " "))
				rem := strings.TrimLeft(s[lastSpaceByte:], " ")
				cur.Reset()
				cur.WriteString(rem)
				curW = uniseg.StringWidth(rem)
				lastSpaceByte = -1
				lastSpaceW = 0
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
				lastSpaceW = 0
			}
		}
		if curW == 0 && c.str == " " {
			continue
		}
		if c.str == " " {
			lastSpaceByte = cur.Len()
			lastSpaceW = curW
		}
		cur.WriteString(c.str)
		curW += c.w
		_ = lastSpaceW
	}
	if cur.Len() > 0 || len(result) == 0 {
		result = append(result, cur.String())
	}
	return result
}

// padStyledLine pads an already-truncated ANSI-styled string to exact visual width w
// (using grapheme width of its stripped content) and terminates with ANSI reset.
func padStyledLine(styled string, w int) string {
	if w <= 0 {
		return ""
	}
	visW := graphemeWidth(styled)
	if visW > w {
		// Safety fallback: strip styling and hard-truncate on grapheme boundary so it NEVER overflows.
		plain := trimCells(sanitizeSingleLine(styled), w)
		visW = uniseg.StringWidth(plain)
		styled = isolateIfRTL(plain)
	}
	var b strings.Builder
	b.Grow(len(styled) + max(0, w-visW) + len(ansiReset))
	b.WriteString(styled)
	b.WriteString(ansiReset)
	if visW < w {
		b.WriteString(strings.Repeat(" ", w-visW))
	}
	return b.String()
}

// renderBoxLines draws a rounded-border pane of EXACT outer size (innerW+2) x (innerH+2).
// Every inner line is guaranteed to occupy exactly innerW visual cells using grapheme widths,
// preventing border drift from ZWJ emojis, variation selectors, or RTL text.
func renderBoxLines(innerLines []string, innerW, innerH int, focused bool) []string {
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
	horiz := strings.Repeat("─", innerW)
	out := make([]string, innerH+2)
	out[0] = bc + "╭" + horiz + "╮" + ansiReset
	for i := 0; i < innerH; i++ {
		line := ""
		if i < len(innerLines) {
			line = innerLines[i]
		}
		out[i+1] = bc + "│" + ansiReset + padStyledLine(line, innerW) + bc + "│" + ansiReset
	}
	out[innerH+1] = bc + "╰" + horiz + "╯" + ansiReset
	return out
}
