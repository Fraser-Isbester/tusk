// Package clipboard copies text to the user's clipboard from a terminal UI.
//
// Tusk is often run on a bastion over SSH, where no native clipboard tool can
// reach the user's desktop, so the default mechanism is the OSC 52 terminal
// escape sequence: the terminal emulator on the user's side writes the
// clipboard. Native tools (pbcopy, wl-copy, xclip, xsel) are used in addition
// when a local display is evident.
//
// Everything that can touch the outside world is injected (environment
// lookups, PATH lookups, process execution, the terminal writer), so the
// selection logic and the encoders are specified without a terminal.
package clipboard

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Clipboard puts text on the user's clipboard. Copy blocks, so callers run it
// off the UI goroutine. Text is sanitized by every implementation; see
// Sanitize.
type Clipboard interface {
	Copy(text string) error
}

// Mode is the configured clipboard mechanism (the `clipboard:` setting).
type Mode string

const (
	// Auto uses OSC 52, plus a native tool when a local display is evident.
	Auto Mode = "auto"
	// OSC52 uses only the OSC 52 escape sequence.
	OSC52 Mode = "osc52"
	// Native uses only a native tool (pbcopy, wl-copy, xclip, xsel).
	Native Mode = "native"
	// Off disables copying.
	Off Mode = "off"
)

// ParseMode validates a configured value. Empty means Auto; case and
// surrounding space are ignored.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case "":
		return Auto, nil
	case Auto, OSC52, Native, Off:
		return m, nil
	}
	return "", fmt.Errorf("invalid clipboard %q: want auto, osc52, native or off", s)
}

// ErrDisabled is returned by Copy when the mode is off.
var ErrDisabled = errors.New("clipboard is disabled (clipboard: off)")

// TruncatedError reports a copy that succeeded but was cut to fit a limit.
// Copied and Total are byte counts of the text, notice excluded. Callers
// treat it as a warning, not a failure: errors.As, then show it.
type TruncatedError struct{ Copied, Total int }

func (e *TruncatedError) Error() string {
	return fmt.Sprintf("truncated to %d of %d bytes to fit the terminal clipboard limit", e.Copied, e.Total)
}

// Sanitize removes what must never reach a clipboard from text that came from
// a database: ESC, BEL and every other C0 control except tab and newline, DEL,
// the C1 controls (U+0080 to U+009F, which some terminals read as CSI/OSC
// introducers), carriage returns (they overwrite a pasted line), and the
// bidirectional overrides that make pasted text read differently from what it
// is. Invalid UTF-8 becomes U+FFFD. OSC 52 itself is immune, since the payload
// is base64, but the text is pasted into shells and chat later; a pasted ESC
// sequence can run in a terminal that has no bracketed paste. Every Clipboard
// applies it, so no caller can forget.
func Sanitize(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			return -1
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f:
			return -1
		}
		return r
	}, s)
}

// cutBytes shortens s to at most n bytes without splitting a UTF-8 sequence.
func cutBytes(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Chars is the number of characters (runes) in s, what status messages report.
func Chars(s string) int { return utf8.RuneCountInString(s) }
