package media

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectGraphicsProto(t *testing.T) {
	if got := DetectGraphicsProto(func(k string) string {
		if k == "KITTY_WINDOW_ID" {
			return "1"
		}
		return ""
	}); got != ProtoKitty {
		t.Fatalf("got %v, want ProtoKitty", got)
	}
	if got := DetectGraphicsProto(func(k string) string {
		if k == "TERM" {
			return "foot"
		}
		return ""
	}); got != ProtoSixel {
		t.Fatalf("got %v, want ProtoSixel", got)
	}
	if got := DetectGraphicsProto(func(k string) string {
		if k == "TERM" {
			return "xterm-256color"
		}
		return ""
	}); got != ProtoNone {
		t.Fatalf("got %v, want ProtoNone", got)
	}
}

func TestFormatMediaChip(t *testing.T) {
	got := FormatMediaChip("image", 1468006, true)
	if got != "[Image: 1.4 MB · press 'o' to view]" {
		t.Fatalf("FormatMediaChip = %q", got)
	}
}

func TestKittyAndSixelRenderInlineImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 80, B: 40, A: 255})
		}
	}
	p := filepath.Join(t.TempDir(), "sample.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	kitty, err := RenderInlineImage(p, ProtoKitty, 20, 10)
	if err != nil || !strings.HasPrefix(kitty, "\x1b_Ga=T,f=100") || !strings.HasSuffix(kitty, "\x1b\\") {
		t.Fatalf("unexpected kitty sequence: %q (err=%v)", kitty, err)
	}
	sixel, err := RenderInlineImage(p, ProtoSixel, 20, 10)
	if err != nil || !strings.HasPrefix(sixel, "\x1bPq") || !strings.HasSuffix(sixel, "\x1b\\") {
		t.Fatalf("unexpected sixel sequence: %q (err=%v)", sixel, err)
	}
}
