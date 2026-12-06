package tui

import (
	"errors"
	"fmt"
	"time"

	"github.com/fraser-isbester/tusk/internal/clipboard"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// Copying: y puts the most useful thing for the current screen on the
// clipboard, Y the whole row or page as text. What that is comes from the
// view (views.Copyable); how it gets there is a clipboard.Clipboard chosen at
// startup (OSC 52 by default).
//
// Threading. Key handlers run on tview's event loop. Copy can block (a native
// tool is a process), so it runs in a goroutine and reports back through
// a.post. The OSC 52 backend writes its escape sequence to the terminal from
// that goroutine's call, but only through a.writeTerminal, which hands the
// write to the event loop with QueueUpdate. tcell draws on the same loop, so
// the sequence is never interleaved with a frame, and nothing writes to the
// terminal while tcell holds it from another goroutine.
//
// tcell has Screen.SetClipboard, and it would be the natural choice. It is not
// used because it only emits when tcell's terminfo entry for $TERM is flagged
// XTermLike, which is unknowable from outside and false for `screen`,
// `linux` and most dynamically loaded entries, the usual TERM inside tmux.
// There it does nothing and says nothing, so tusk would report "Copied" for
// text that went nowhere. Writing the sequence ourselves works wherever the
// terminal (and tmux with `set-clipboard on`) understands OSC 52.

// flashFor is how long a status message replaces the key hints.
const flashFor = 4 * time.Second

// Flash colors, as tview tags.
const (
	flashOK   = "#00D700"
	flashWarn = "#FFD700"
	flashErr  = "#FF5F5F"
)

type flash struct {
	msg, color string
	until      time.Time
}

// flashStatus shows msg in the status bar in place of the key hints for a few
// seconds. Call it on the event loop (key handlers, QueueUpdate callbacks); it
// repaints the bar itself.
func (a *App) flashStatus(msg, color string) {
	a.flashMu.Lock()
	a.flash = flash{msg: msg, color: color, until: a.now().Add(flashFor)}
	a.flashMu.Unlock()
	a.updateStatus()
}

// activeFlash is the message to show now, if one is live.
func (a *App) activeFlash() (flash, bool) {
	a.flashMu.Lock()
	defer a.flashMu.Unlock()
	if a.flash.msg == "" || !a.now().Before(a.flash.until) {
		return flash{}, false
	}
	return a.flash, true
}

// flashExpired reports whether a message has just run out, and forgets it, so
// the status clock repaints the hints back exactly once.
func (a *App) flashExpired() bool {
	a.flashMu.Lock()
	defer a.flashMu.Unlock()
	if a.flash.msg == "" || a.now().Before(a.flash.until) {
		return false
	}
	a.flash = flash{}
	return true
}

// errQuitting is what a hand-off to the event loop reports once the app is quitting.
var errQuitting = errors.New("tusk is quitting")

// writeTerminal writes an escape sequence to the terminal on the event loop.
// It must be called from a goroutine that is not the event loop (it waits for
// the loop), which is how copyText calls the clipboard.
func (a *App) writeTerminal(seq string) error {
	errc := make(chan error, 1)
	ran := false // written on the loop, read after QueueUpdate returned
	a.ui.QueueUpdate(func() { ran = true; errc <- a.tty(seq) })
	if !ran {
		return errQuitting
	}
	return <-errc
}

// copySelected is the y (record false) and Y (record true) key.
func (a *App) copySelected(record bool) {
	if a.clipMode == clipboard.Off {
		a.flashStatus(clipboard.ErrDisabled.Error(), flashWarn)
		return
	}
	p, err := a.copyPayload(record)
	if err != nil {
		a.flashStatus(err.Error(), flashWarn)
		return
	}
	a.copyText(p)
}

// copyPayload asks what the current screen offers: a list view that knows
// (queries, transactions, slow statements), a detail page, or, for any other
// list, the selected row.
func (a *App) copyPayload(record bool) (views.CopyPayload, error) {
	if v, ok := a.viewMap[a.activeView]; ok {
		if c, ok := v.(views.Copyable); ok {
			return c.CopyPayload(record)
		}
		return views.TableRow(v.Table())
	}
	if _, item := a.pages.GetFrontPage(); item != nil {
		if c, ok := item.(views.Copyable); ok {
			return c.CopyPayload(record)
		}
	}
	return views.CopyPayload{}, errors.New("nothing to copy here")
}

// copyText sends p to the clipboard off the event loop and reports the
// outcome in the status bar.
func (a *App) copyText(p views.CopyPayload) {
	text := clipboard.Sanitize(p.Text)
	if text == "" {
		a.flashStatus("nothing to copy", flashWarn)
		return
	}
	clip := a.clip
	go func() {
		err := clip.Copy(text)
		a.post(func() { a.showCopyResult(text, p.What, err) })
	}()
}

func (a *App) showCopyResult(text, what string, err error) {
	var trunc *clipboard.TruncatedError
	switch {
	case err == nil:
		a.flashStatus(fmt.Sprintf("Copied %d chars (%s)", clipboard.Chars(text), what), flashOK)
	case errors.As(err, &trunc):
		a.flashStatus(fmt.Sprintf("Copied %d of %d bytes (%s), truncated to fit the terminal clipboard limit", trunc.Copied, trunc.Total, what), flashWarn)
	case errors.Is(err, clipboard.ErrDisabled):
		a.flashStatus(err.Error(), flashWarn)
	default:
		a.flashStatus("Copy failed: "+health.Sanitize(err.Error(), health.MaxRawLen), flashErr)
	}
}
