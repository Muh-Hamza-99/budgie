package media

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// GraphicsProto identifies the terminal inline image protocol supported by the user's terminal.
type GraphicsProto int

const (
	ProtoNone GraphicsProto = iota
	ProtoKitty
	ProtoSixel
)

// DetectGraphicsProto inspects terminal environment variables for Kitty or Sixel support.
func DetectGraphicsProto(getenv func(string) string) GraphicsProto {
	if getenv == nil {
		getenv = os.Getenv
	}
	term := strings.ToLower(getenv("TERM"))
	termProg := strings.ToLower(getenv("TERM_PROGRAM"))
	if getenv("KITTY_WINDOW_ID") != "" || strings.Contains(term, "kitty") || strings.Contains(termProg, "ghostty") || strings.Contains(termProg, "wezterm") {
		return ProtoKitty
	}
	if strings.Contains(term, "sixel") || strings.Contains(term, "foot") || strings.Contains(term, "mlterm") || strings.Contains(termProg, "iterm") {
		return ProtoSixel
	}
	return ProtoNone
}

// FormatMediaChip returns the fallback metadata placeholder chip shown in the TUI timeline.
func FormatMediaChip(mediaType string, sizeBytes int64, downloaded bool) string {
	label := "File"
	switch strings.ToLower(mediaType) {
	case "image":
		label = "Image"
	case "video":
		label = "Video"
	case "audio":
		label = "Audio"
	case "document":
		label = "Document"
	}
	sizeStr := formatHumanSize(sizeBytes)
	action := "press 'o' to download & view"
	if downloaded {
		action = "press 'o' to view"
	}
	if sizeStr != "" {
		return fmt.Sprintf("[%s: %s · %s]", label, sizeStr, action)
	}
	return fmt.Sprintf("[%s · %s]", label, action)
}

func formatHumanSize(n int64) string {
	if n <= 0 {
		return ""
	}
	const (
		kb = 1024
		mb = 1024 * kb
	)
	switch {
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// EncodeKittyPNG encodes PNG bytes into Kitty Graphics Protocol chunked APC escape sequences
// (4096-byte base64 chunks, PNG format f=100, action a=T).
func EncodeKittyPNG(pngData []byte, cols, rows int) string {
	encoded := base64.StdEncoding.EncodeToString(pngData)
	const chunkSize = 4096
	var sb strings.Builder
	for i := 0; i < len(encoded); i += chunkSize {
		end := i + chunkSize
		more := 1
		if end >= len(encoded) {
			end = len(encoded)
			more = 0
		}
		if i == 0 {
			sb.WriteString(fmt.Sprintf("\x1b_Ga=T,f=100,c=%d,r=%d,m=%d;%s\x1b\\", cols, rows, more, encoded[i:end]))
		} else {
			sb.WriteString(fmt.Sprintf("\x1b_Gm=%d;%s\x1b\\", more, encoded[i:end]))
		}
	}
	return sb.String()
}

// EncodeSixelImage renders a small downsampled Sixel DCS escape sequence for an image.
func EncodeSixelImage(img image.Image, maxW, maxH int) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ""
	}
	if maxW <= 0 {
		maxW = 240
	}
	if maxH <= 0 {
		maxH = 120
	}
	stepX := max(1, w/maxW)
	stepY := max(1, h/maxH)
	sw, sh := w/stepX, h/stepY

	// Quantize into a compact 3x3x3 = 27-color RGB palette.
	var sb strings.Builder
	sb.WriteString("\x1bPq")
	for idx := 0; idx < 27; idx++ {
		r := (idx / 9) * 50
		g := ((idx / 3) % 3) * 50
		bl := (idx % 3) * 50
		sb.WriteString(fmt.Sprintf("#%d;2;%d;%d;%d", idx, r, g, bl))
	}

	colorAt := func(x, y int) int {
		r, g, bl, _ := img.At(b.Min.X+x*stepX, b.Min.Y+y*stepY).RGBA()
		ri := int((r >> 8) * 3 / 256)
		gi := int((g >> 8) * 3 / 256)
		bi := int((bl >> 8) * 3 / 256)
		return ri*9 + gi*3 + bi
	}

	for band := 0; band < sh; band += 6 {
		used := make(map[int]bool)
		for y := band; y < band+6 && y < sh; y++ {
			for x := 0; x < sw; x++ {
				used[colorAt(x, y)] = true
			}
		}
		first := true
		for cIdx := 0; cIdx < 27; cIdx++ {
			if !used[cIdx] {
				continue
			}
			if !first {
				sb.WriteByte('$')
			}
			first = false
			sb.WriteString(fmt.Sprintf("#%d", cIdx))
			for x := 0; x < sw; x++ {
				var bits byte
				for bit := 0; bit < 6 && band+bit < sh; bit++ {
					if colorAt(x, band+bit) == cIdx {
						bits |= 1 << bit
					}
				}
				sb.WriteByte(63 + bits)
			}
		}
		sb.WriteByte('-')
	}
	sb.WriteString("\x1b\\")
	return sb.String()
}

// RenderInlineImage loads an image file and encodes it for proto, returning "" if unsupported or unreadable.
func RenderInlineImage(path string, proto GraphicsProto, cols, rows int) (string, error) {
	if proto == ProtoNone {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return "", err
	}
	switch proto {
	case ProtoKitty:
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return "", err
		}
		return EncodeKittyPNG(buf.Bytes(), cols, rows), nil
	case ProtoSixel:
		return EncodeSixelImage(img, cols*8, rows*16), nil
	default:
		return "", nil
	}
}

// OpenExternal launches the OS default viewer for path (non-blocking).
func OpenExternal(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	return cmd.Start()
}
