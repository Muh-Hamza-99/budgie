package qr

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEncodeAndRenderWhatsAppPayload(t *testing.T) {
	payload := "https://wa.me/settings/linked_devices#2@ABC1234567890XYZ,AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=,BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=,CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC=,9"
	code, err := Encode(payload)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if code.Version < 7 || code.Size != 17+4*code.Version {
		t.Fatalf("unexpected version/size: v=%d size=%d", code.Version, code.Size)
	}
	if !code.Modules[0][0] || !code.Modules[6][6] || !code.Modules[3][3] {
		t.Fatal("top-left finder pattern malformed")
	}

	rendered := code.RenderHalfBlocks()
	lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")
	wantLines := (code.Size + 8 + 1) / 2
	if len(lines) != wantLines {
		t.Fatalf("rendered lines = %d, want %d", len(lines), wantLines)
	}

	ansiHalf := code.RenderANSIHalfBlocks()
	if !strings.Contains(ansiHalf, "\x1b[107m") || !strings.Contains(ansiHalf, "\x1b[40m") {
		t.Fatal("expected ANSI bright-white/black background escapes in RenderANSIHalfBlocks")
	}
	ansiSolid := code.RenderANSISolidBlocks()
	if strings.ContainsAny(ansiSolid, "▀▄█") {
		t.Fatal("RenderANSISolidBlocks must not contain Unicode block glyphs")
	}

	// Verify row-6 / col-6 alignment patterns exist on v7+ (regression test).
	v7, err := Encode(strings.Repeat("A", 140))
	if err != nil || v7.Version != 7 {
		t.Fatalf("expected v7, got v%d err=%v", v7.Version, err)
	}
	// v7 alignment centers include (6, 22) and (22, 6): center + ring at +/-2 must be dark, +/-1 light.
	for _, pt := range [][2]int{{6, 22}, {22, 6}, {22, 22}, {38, 38}} {
		r, c := pt[0], pt[1]
		if !v7.Modules[r][c] || v7.Modules[r-1][c] || !v7.Modules[r-2][c] {
			t.Fatalf("v7 alignment pattern at (%d,%d) malformed", r, c)
		}
	}

	// Verify real ISO/IEC 18004 scannability across v1, v7, v9, v11 using macOS CoreImage when available!
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("osascript"); err == nil {
			cases := []string{
				"hello world",
				strings.Repeat("A", 140), // v7 (has row-6/col-6 alignment patterns)
				payload,                  // v9 realistic WhatsApp URL payload
				strings.Repeat("W", 290), // v11 (16-bit byte count + 4 blocks)
			}
			jxa := `
ObjC.import("Quartz");
ObjC.import("CoreImage");
ObjC.import("Foundation");
function run(argv) {
	var url = $.NSURL.fileURLWithPath(argv[0]);
	var img = $.CIImage.imageWithContentsOfURL(url);
	var ctxOpts = $.NSDictionary.dictionaryWithObjectForKey($(true), $.kCIContextUseSoftwareRenderer);
	var ctx = $.CIContext.contextWithOptions(ctxOpts);
	var opts = $.NSDictionary.dictionaryWithObjectForKey($.CIDetectorAccuracyHigh, $.CIDetectorAccuracy);
	var det = $.CIDetector.detectorOfTypeContextOptions($.CIDetectorTypeQRCode, ctx, opts);
	var feats = det.featuresInImage(img);
	if (feats.count === 0) return "";
	return ObjC.unwrap(feats.objectAtIndex(0).messageString);
}
`
			for _, tc := range cases {
				c, err := Encode(tc)
				if err != nil {
					t.Fatalf("Encode(len=%d): %v", len(tc), err)
				}
				pngBytes, err := c.RenderPNG(8)
				if err != nil {
					t.Fatalf("RenderPNG: %v", err)
				}
				p := filepath.Join(t.TempDir(), "qr.png")
				if err := os.WriteFile(p, pngBytes, 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("osascript", "-l", "JavaScript", "-e", jxa, "--", p)
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					if strings.Contains(stderr.String(), "Connection invalid") || strings.Contains(stderr.String(), "index 0 beyond bounds") {
						t.Logf("CoreImage unavailable in sandbox, skipping external decode")
						break
					}
					t.Fatalf("CoreImage osascript failed: %v (%s)", err, stderr.String())
				}
				got := strings.TrimSpace(string(out))
				if got != tc {
					t.Fatalf("CoreImage QR decode FAILED for v%d (len=%d)!\ngot:  %q\nwant: %q", c.Version, len(tc), got, tc)
				}
				t.Logf("CoreImage decoded QR v%d (%dx%d, %d bytes) cleanly!", c.Version, c.Size, c.Size, len(tc))
			}
		}
	}
}
