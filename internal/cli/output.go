package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Output handles TTY-aware plain/styled rendering and structured --json output.
type Output struct {
	Out      io.Writer
	Err      io.Writer
	JSONMode bool
	Color    bool
}

// NewOutput constructs an Output that auto-detects TTY and respects NO_COLOR/TERM=dumb.
func NewOutput(out, errOut io.Writer, jsonMode, noColor bool) *Output {
	color := !jsonMode && !noColor && IsTTY(out) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	return &Output{
		Out:      out,
		Err:      errOut,
		JSONMode: jsonMode,
		Color:    color,
	}
}

// IsTTY returns true if w is an *os.File attached to a character device terminal.
func IsTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

// WriteJSON encodes v as a single compact JSON line to Out.
func (o *Output) WriteJSON(v any) error {
	enc := json.NewEncoder(o.Out)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// Style wraps s in an ANSI escape code only when Color is enabled.
func (o *Output) Style(code, s string) string {
	if !o.Color || code == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (o *Output) Bold(s string) string   { return o.Style("1", s) }
func (o *Output) Dim(s string) string    { return o.Style("2", s) }
func (o *Output) Green(s string) string  { return o.Style("32", s) }
func (o *Output) Yellow(s string) string { return o.Style("33", s) }
func (o *Output) Cyan(s string) string   { return o.Style("36", s) }
func (o *Output) Red(s string) string    { return o.Style("31", s) }

// Printf writes formatted text to Out.
func (o *Output) Printf(format string, args ...any) {
	_, _ = fmt.Fprintf(o.Out, format, args...)
}

// Errorf writes formatted text to Err.
func (o *Output) Errorf(format string, args ...any) {
	_, _ = fmt.Fprintf(o.Err, format, args...)
}
