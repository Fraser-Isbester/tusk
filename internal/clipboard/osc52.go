package clipboard

import (
	"encoding/base64"
	"fmt"
)

// MaxOSC52Base64 is the most base64 characters one OSC 52 sequence carries.
// Terminals cap the sequence (xterm at 100000 bytes, hterm and several others
// near 75000) and drop an over-long one without a word, so tusk stays under
// the lowest common cap. It fits 55500 bytes of text.
const MaxOSC52Base64 = 74000

// maxOSC52Raw is the text that base64-encodes to at most MaxOSC52Base64.
const maxOSC52Raw = MaxOSC52Base64 / 4 * 3

// truncationNotice is appended to text that had to be cut, so a paste shows
// that it is partial. It starts a new line and is an SQL line comment, so a
// truncated statement stays harmless to run as far as the comment goes.
func truncationNotice(copied, total int) string {
	return fmt.Sprintf("\n-- [truncated by tusk: copied %d of %d bytes]", copied, total)
}

// EncodeOSC52 builds the escape sequence that sets the system clipboard ("c")
// to text, terminated with BEL, which every terminal that implements OSC 52
// accepts. The text is sanitized first. When it does not fit under
// MaxOSC52Base64 it is cut on a character boundary, a visible notice is
// appended, and truncated is true; copied and total are the byte counts of the
// text kept and of the sanitized original.
func EncodeOSC52(text string) (seq string, copied, total int, truncated bool) {
	text = Sanitize(text)
	total = len(text)
	if total > maxOSC52Raw {
		// The notice carries two numbers; reserve room for the longest it
		// can be (total twice) so the whole payload still fits.
		reserve := len(truncationNotice(total, total))
		text = cutBytes(text, maxOSC52Raw-reserve)
		copied = len(text)
		text += truncationNotice(copied, total)
		truncated = true
	} else {
		copied = total
	}
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a", copied, total, truncated
}

// OSC52Clipboard copies through the terminal emulator with the OSC 52 sequence.
type OSC52Clipboard struct {
	write func(seq string) error
}

// NewOSC52 returns a clipboard that sends each sequence through write. write
// must put the whole sequence on the terminal in one piece and must not
// interleave with the UI's own drawing; the TUI runs it on its event loop.
func NewOSC52(write func(seq string) error) *OSC52Clipboard { return &OSC52Clipboard{write: write} }

// Copy sends text to the terminal. It returns a *TruncatedError (the copy
// happened) when the text had to be cut to fit MaxOSC52Base64. A write that
// succeeds does not prove the terminal honored the sequence; there is no
// acknowledgment in the protocol.
func (o *OSC52Clipboard) Copy(text string) error {
	seq, copied, total, truncated := EncodeOSC52(text)
	if err := o.write(seq); err != nil {
		return fmt.Errorf("writing to the terminal: %w", err)
	}
	if truncated {
		return &TruncatedError{Copied: copied, Total: total}
	}
	return nil
}
