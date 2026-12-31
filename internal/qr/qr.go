package qr

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
)

// Code represents a rendered QR symbol matrix (true = dark module).
type Code struct {
	Version int
	Size    int
	Modules [][]bool
}

type versionSpec struct {
	version   int
	ecPerBlk  int
	g1Blocks  int
	g1Data    int
	g2Blocks  int
	g2Data    int
	align     []int
}

// ISO/IEC 18004 ECC Level L specs for Versions 1..12 (up to 367 bytes in byte mode).
var versionSpecs = []versionSpec{
	{1, 7, 1, 19, 0, 0, nil},
	{2, 10, 1, 34, 0, 0, []int{6, 18}},
	{3, 15, 1, 55, 0, 0, []int{6, 22}},
	{4, 20, 1, 80, 0, 0, []int{6, 26}},
	{5, 26, 1, 108, 0, 0, []int{6, 30}},
	{6, 18, 2, 68, 0, 0, []int{6, 34}},
	{7, 20, 2, 78, 0, 0, []int{6, 22, 38}},
	{8, 24, 2, 97, 0, 0, []int{6, 24, 42}},
	{9, 30, 2, 116, 0, 0, []int{6, 26, 46}},
	{10, 18, 2, 68, 2, 69, []int{6, 28, 50}},
	{11, 20, 4, 81, 0, 0, []int{6, 30, 54}},
	{12, 24, 2, 92, 2, 93, []int{6, 32, 58}},
}

// Encode builds a byte-mode Level-L QR code for data.
func Encode(data string) (*Code, error) {
	raw := []byte(data)
	var spec *versionSpec
	for i := range versionSpecs {
		s := &versionSpecs[i]
		totalData := s.g1Blocks*s.g1Data + s.g2Blocks*s.g2Data
		overhead := 2 // 4-bit mode + 8-bit len + 4-bit terminator = 16 bits
		if s.version >= 10 {
			overhead = 3 // 4-bit mode + 16-bit len + 4-bit terminator = 24 bits
		}
		if len(raw)+overhead <= totalData {
			spec = s
			break
		}
	}
	if spec == nil {
		return nil, errors.New("qr: payload too large for versions 1..12")
	}

	codewords := buildCodewords(raw, *spec)
	size := 17 + 4*spec.version

	// Construct base function matrix & reserved mask.
	base := makeMatrix(size)
	reserved := makeMatrix(size)
	placeFunctionPatterns(base, reserved, *spec)
	placeDataBits(base, reserved, codewords)

	// Pick mask with lowest penalty (evaluate masks 0..7).
	bestMask := 0
	bestPenalty := 1 << 30
	var best [][]bool
	for mask := 0; mask < 8; mask++ {
		cand := cloneMatrix(base)
		applyMask(cand, reserved, mask)
		placeFormatInfo(cand, mask)
		if spec.version >= 7 {
			placeVersionInfo(cand, spec.version)
		}
		if p := penaltyScore(cand); p < bestPenalty {
			bestPenalty = p
			bestMask = mask
			best = cand
		}
	}
	_ = bestMask
	return &Code{Version: spec.version, Size: size, Modules: best}, nil
}

// RenderHalfBlocks renders the QR code with plain UTF-8 half-block characters (no ANSI escapes).
func (c *Code) RenderHalfBlocks() string {
	const quiet = 4
	total := c.Size + 2*quiet
	at := func(r, col int) bool {
		mr, mc := r-quiet, col-quiet
		if mr < 0 || mr >= c.Size || mc < 0 || mc >= c.Size {
			return false
		}
		return c.Modules[mr][mc]
	}

	var sb strings.Builder
	for r := 0; r < total; r += 2 {
		for col := 0; col < total; col++ {
			top := at(r, col)
			bot := r+1 < total && at(r+1, col)
			switch {
			case !top && !bot:
				sb.WriteRune('█')
			case !top && bot:
				sb.WriteRune('▀')
			case top && !bot:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

// RenderANSIHalfBlocks renders a compact terminal QR code using explicit ANSI black/bright-white
// foreground and background colors so character cells touch seamlessly without dark line-height gaps.
func (c *Code) RenderANSIHalfBlocks() string {
	const quiet = 4
	total := c.Size + 2*quiet
	at := func(r, col int) bool {
		mr, mc := r-quiet, col-quiet
		if mr < 0 || mr >= c.Size || mc < 0 || mc >= c.Size {
			return false
		}
		return c.Modules[mr][mc]
	}

	const (
		ansiWW = "\x1b[107m"    // white top + white bottom (solid bright-white bg space)
		ansiBB = "\x1b[40m"     // black top + black bottom (solid black bg space)
		ansiBW = "\x1b[30;107m" // black fg on bright-white bg (used for both ▀ and ▄)
		ansiReset = "\x1b[0m"
	)

	var sb strings.Builder
	for r := 0; r < total; r += 2 {
		prevStyle := ""
		for col := 0; col < total; col++ {
			top := at(r, col)
			bot := r+1 < total && at(r+1, col)
			var style string
			var ch rune
			switch {
			case !top && !bot:
				style, ch = ansiWW, ' '
			case top && bot:
				style, ch = ansiBB, ' '
			case top && !bot:
				style, ch = ansiBW, '▀'
			default: // !top && bot
				style, ch = ansiBW, '▄'
			}
			if style != prevStyle {
				sb.WriteString(style)
				prevStyle = style
			}
			sb.WriteRune(ch)
		}
		sb.WriteString(ansiReset)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// RenderANSISolidBlocks renders the QR code using pure 2-space ANSI background-colored cells
// (zero Unicode block glyphs), eliminating all font line-height gaps on any terminal.
func (c *Code) RenderANSISolidBlocks() string {
	const quiet = 4
	total := c.Size + 2*quiet
	const (
		ansiWhite = "\x1b[107m"
		ansiBlack = "\x1b[40m"
		ansiReset = "\x1b[0m"
	)
	var sb strings.Builder
	for r := 0; r < total; r++ {
		prev := ""
		for col := 0; col < total; col++ {
			mr, mc := r-quiet, col-quiet
			dark := mr >= 0 && mr < c.Size && mc >= 0 && mc < c.Size && c.Modules[mr][mc]
			style := ansiWhite
			if dark {
				style = ansiBlack
			}
			if style != prev {
				sb.WriteString(style)
				prev = style
			}
			sb.WriteString("  ")
		}
		sb.WriteString(ansiReset)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// RenderPNG encodes the QR code as a crisp black-on-white PNG with a 4-module quiet zone.
func (c *Code) RenderPNG(scale int) ([]byte, error) {
	if scale <= 0 {
		scale = 6
	}
	const quiet = 4
	dim := (c.Size + 2*quiet) * scale
	img := image.NewGray(image.Rect(0, 0, dim, dim))
	for y := 0; y < dim; y++ {
		mr := y/scale - quiet
		for x := 0; x < dim; x++ {
			mc := x/scale - quiet
			v := uint8(255)
			if mr >= 0 && mr < c.Size && mc >= 0 && mc < c.Size && c.Modules[mr][mc] {
				v = 0
			}
			img.SetGray(x, y, color.Gray{Y: v})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildCodewords(raw []byte, spec versionSpec) []byte {
	totalData := spec.g1Blocks*spec.g1Data + spec.g2Blocks*spec.g2Data
	var bits []byte
	pushBits := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}

	// Byte mode indicator (0100).
	pushBits(0b0100, 4)
	if spec.version >= 10 {
		pushBits(len(raw), 16)
	} else {
		pushBits(len(raw), 8)
	}
	for _, b := range raw {
		pushBits(int(b), 8)
	}
	// Terminator up to 4 zero bits.
	for i := 0; i < 4 && len(bits) < totalData*8; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}

	data := make([]byte, 0, totalData)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			b = (b << 1) | bits[i+j]
		}
		data = append(data, b)
	}
	padBytes := [2]byte{0xEC, 0x11}
	for i := 0; len(data) < totalData; i++ {
		data = append(data, padBytes[i%2])
	}

	// Split into RS blocks and compute EC codewords per block.
	numBlocks := spec.g1Blocks + spec.g2Blocks
	dataBlocks := make([][]byte, numBlocks)
	ecBlocks := make([][]byte, numBlocks)
	gen := rsGenerator(spec.ecPerBlk)

	offset := 0
	for i := 0; i < numBlocks; i++ {
		blen := spec.g1Data
		if i >= spec.g1Blocks {
			blen = spec.g2Data
		}
		blk := data[offset : offset+blen]
		offset += blen
		dataBlocks[i] = blk
		ecBlocks[i] = rsRemainder(blk, gen)
	}

	// Interleave data codewords, then EC codewords.
	out := make([]byte, 0, totalData+numBlocks*spec.ecPerBlk)
	maxData := spec.g1Data
	if spec.g2Data > maxData {
		maxData = spec.g2Data
	}
	for col := 0; col < maxData; col++ {
		for b := 0; b < numBlocks; b++ {
			if col < len(dataBlocks[b]) {
				out = append(out, dataBlocks[b][col])
			}
		}
	}
	for col := 0; col < spec.ecPerBlk; col++ {
		for b := 0; b < numBlocks; b++ {
			out = append(out, ecBlocks[b][col])
		}
	}
	return out
}

// --- GF(256) Reed-Solomon (primitive poly x^8 + x^4 + x^3 + x^2 + 1 = 0x11D) ---

func gfMul(a, b byte) byte {
	var p byte
	for range 8 {
		if b&1 != 0 {
			p ^= a
		}
		hi := a & 0x80
		a <<= 1
		if hi != 0 {
			a ^= 0x1D
		}
		b >>= 1
	}
	return p
}

func rsGenerator(degree int) []byte {
	g := []byte{1}
	root := byte(1)
	for range degree {
		next := make([]byte, len(g)+1)
		for i := range g {
			next[i] ^= g[i]
			next[i+1] ^= gfMul(g[i], root)
		}
		g = next
		root = gfMul(root, 2)
	}
	return g[1:] // omit leading 1
}

func rsRemainder(data, gen []byte) []byte {
	rem := make([]byte, len(gen))
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[len(rem)-1] = 0
		for i, c := range gen {
			rem[i] ^= gfMul(c, factor)
		}
	}
	return rem
}

// --- Matrix placement ---

func makeMatrix(n int) [][]bool {
	m := make([][]bool, n)
	for i := range m {
		m[i] = make([]bool, n)
	}
	return m
}

func cloneMatrix(src [][]bool) [][]bool {
	dst := make([][]bool, len(src))
	for i := range src {
		dst[i] = append([]bool(nil), src[i]...)
	}
	return dst
}

func placeFunctionPatterns(m, res [][]bool, spec versionSpec) {
	n := len(m)
	// Finder patterns + separators (top-left, top-right, bottom-left).
	placeFinder := func(r0, c0 int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := r0+dr, c0+dc
				if r < 0 || r >= n || c < 0 || c >= n {
					continue
				}
				res[r][c] = true
				if dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 {
					dark := dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4)
					m[r][c] = dark
				}
			}
		}
	}
	placeFinder(0, 0)
	placeFinder(0, n-7)
	placeFinder(n-7, 0)

	// Timing patterns.
	for i := 8; i < n-8; i++ {
		dark := i%2 == 0
		m[6][i], res[6][i] = dark, true
		m[i][6], res[i][6] = dark, true
	}

	// Alignment patterns (skip only the 3 corners overlapping finder patterns).
	lastIdx := len(spec.align) - 1
	for ri, r := range spec.align {
		for ci, c := range spec.align {
			if (ri == 0 && ci == 0) || (ri == 0 && ci == lastIdx) || (ri == lastIdx && ci == 0) {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					res[r+dr][c+dc] = true
					m[r+dr][c+dc] = dr == -2 || dr == 2 || dc == -2 || dc == 2 || (dr == 0 && dc == 0)
				}
			}
		}
	}

	// Reserve format info strips + dark module.
	for i := 0; i <= 8; i++ {
		if i != 6 {
			res[8][i] = true
			res[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		res[8][n-1-i] = true
	}
	for i := 0; i < 7; i++ {
		res[n-1-i][8] = true
	}
	m[n-8][8] = true
	res[n-8][8] = true

	// Reserve version info areas for v >= 7.
	if spec.version >= 7 {
		for i := 0; i < 6; i++ {
			for j := 0; j < 3; j++ {
				res[i][n-11+j] = true
				res[n-11+j][i] = true
			}
		}
	}
}

func placeDataBits(m, res [][]bool, codewords []byte) {
	n := len(m)
	bitIdx := 0
	totalBits := len(codewords) * 8
	upward := true
	for col := n - 1; col >= 1; col -= 2 {
		if col == 6 {
			col = 5
		}
		for step := 0; step < n; step++ {
			r := step
			if upward {
				r = n - 1 - step
			}
			for dx := 0; dx < 2; dx++ {
				c := col - dx
				if res[r][c] {
					continue
				}
				var bit bool
				if bitIdx < totalBits {
					bit = (codewords[bitIdx/8]>>(7-(bitIdx%8)))&1 == 1
					bitIdx++
				}
				m[r][c] = bit
			}
		}
		upward = !upward
	}
}

func applyMask(m, res [][]bool, mask int) {
	n := len(m)
	for r := 0; r < n; r++ {
		for c := 0; c < n; c++ {
			if res[r][c] {
				continue
			}
			var invert bool
			switch mask {
			case 0:
				invert = (r+c)%2 == 0
			case 1:
				invert = r%2 == 0
			case 2:
				invert = c%3 == 0
			case 3:
				invert = (r+c)%3 == 0
			case 4:
				invert = (r/2+c/3)%2 == 0
			case 5:
				invert = (r*c)%2+(r*c)%3 == 0
			case 6:
				invert = ((r*c)%2+(r*c)%3)%2 == 0
			case 7:
				invert = ((r+c)%2+(r*c)%3)%2 == 0
			}
			if invert {
				m[r][c] = !m[r][c]
			}
		}
	}
}

func placeFormatInfo(m [][]bool, mask int) {
	n := len(m)
	// ECC Level L = 01
	data := (0b01 << 3) | mask
	rem := data
	for range 10 {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := ((data << 10) | rem) ^ 0x5412

	bitAt := func(i int) bool { return (bits>>i)&1 == 1 }
	for i := 0; i <= 5; i++ {
		m[8][i] = bitAt(14 - i)
	}
	m[8][7] = bitAt(8)
	m[8][8] = bitAt(7)
	m[7][8] = bitAt(6)
	for i := 9; i < 15; i++ {
		m[14-i][8] = bitAt(14 - i)
	}

	for i := 0; i < 8; i++ {
		m[8][n-1-i] = bitAt(i)
	}
	for i := 8; i < 15; i++ {
		m[n-15+i][8] = bitAt(i)
	}
	m[n-8][8] = true
}

func placeVersionInfo(m [][]bool, version int) {
	n := len(m)
	rem := version
	for range 12 {
		rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
	}
	bits := (version << 12) | rem
	for i := 0; i < 18; i++ {
		bit := (bits>>i)&1 == 1
		a := n - 11 + i%3
		b := i / 3
		m[a][b] = bit
		m[b][a] = bit
	}
}

func penaltyScore(m [][]bool) int {
	n := len(m)
	score := 0
	// Rule 1: 5+ consecutive modules in a row or column.
	for r := 0; r < n; r++ {
		run := 1
		for c := 1; c < n; c++ {
			if m[r][c] == m[r][c-1] {
				run++
				if run == 5 {
					score += 3
				} else if run > 5 {
					score++
				}
			} else {
				run = 1
			}
		}
	}
	for c := 0; c < n; c++ {
		run := 1
		for r := 1; r < n; r++ {
			if m[r][c] == m[r-1][c] {
				run++
				if run == 5 {
					score += 3
				} else if run > 5 {
					score++
				}
			} else {
				run = 1
			}
		}
	}
	// Rule 2: 2x2 blocks of same color.
	for r := 0; r < n-1; r++ {
		for c := 0; c < n-1; c++ {
			v := m[r][c]
			if m[r][c+1] == v && m[r+1][c] == v && m[r+1][c+1] == v {
				score += 3
			}
		}
	}
	return score
}
