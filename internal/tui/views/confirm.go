package views

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// ConfirmButton is one of the two buttons of the confirmation.
type ConfirmButton int

const (
	ButtonNo ConfirmButton = iota // the default: Enter alone never kills
	ButtonYes
)

// ConfirmResult is what a key press decided.
type ConfirmResult int

const (
	ConfirmPending ConfirmResult = iota // keep the dialog open
	ConfirmYes                          // send the request that was shown
	ConfirmNo                           // dismiss, send nothing
)

// Confirm is the state of one open confirmation, with no UI in it so it can be
// tested key by key. It holds the request that was shown, and that is the only
// thing a yes sends.
type Confirm struct {
	req     KillRequest
	focus   ConfirmButton
	decided bool
}

// NewConfirm opens a confirmation for req with the No button focused.
func NewConfirm(req KillRequest) *Confirm { return &Confirm{req: req, focus: ButtonNo} }

// Request returns the request that was shown when the dialog opened.
func (c *Confirm) Request() KillRequest { return c.req }

// Focus returns the focused button.
func (c *Confirm) Focus() ConfirmButton { return c.focus }

// Handle applies a key press. y confirms and n or Esc dismiss, whichever
// button is focused; Enter activates the focused button, which is No until
// Tab, Shift-Tab or an arrow key moves it. Any other key does nothing. The
// first decision is returned once; later keys are ignored, so a held key
// cannot send twice.
func (c *Confirm) Handle(ev *tcell.EventKey) ConfirmResult {
	if c.decided {
		return ConfirmPending
	}
	res := ConfirmPending
	switch ev.Key() {
	case tcell.KeyEscape:
		res = ConfirmNo
	case tcell.KeyEnter:
		res = ConfirmNo
		if c.focus == ButtonYes {
			res = ConfirmYes
		}
	case tcell.KeyTab, tcell.KeyBacktab, tcell.KeyLeft, tcell.KeyRight:
		if c.focus == ButtonNo {
			c.focus = ButtonYes
		} else {
			c.focus = ButtonNo
		}
	case tcell.KeyRune:
		switch ev.Rune() {
		case 'y', 'Y':
			res = ConfirmYes
		case 'n', 'N':
			res = ConfirmNo
		}
	}
	if res != ConfirmPending {
		c.decided = true
	}
	return res
}

const (
	confirmValueWidth = 52
	confirmQueryWidth = 60
	confirmWidth      = 78
)

// Text renders the dialog as tview-tagged text. Everything that came from the
// server is sanitized and escaped.
func (c *Confirm) Text() string {
	s := c.req.Subject
	val := func(v string) string {
		v = oneLine(v, confirmValueWidth)
		if v == "" {
			return "-"
		}
		return tview.Escape(v)
	}
	row := func(label, value string) string {
		return fmt.Sprintf(" [#D78700]%-17s[-] [white]%s[-]\n", label, value)
	}

	var b strings.Builder
	switch c.req.Action {
	case KillTerminate:
		fmt.Fprintf(&b, " [#FF5F5F::b]Terminate session PID %d?[-:-:-]\n\n", s.PID)
	case KillCancel:
		fmt.Fprintf(&b, " [#FFD700::b]Cancel the running query on PID %d?[-:-:-]\n\n", s.PID)
	default:
		fmt.Fprintf(&b, " [#FFD700::b]Run the rule's %s action on PID %d?[-:-:-]\n\n", val(string(c.req.Action)), s.PID)
	}
	b.WriteString(row("PID", fmt.Sprintf("%d", s.PID)))
	b.WriteString(row("User", val(s.User)))
	b.WriteString(row("Application", val(s.App)))
	b.WriteString(row("Database", val(s.Database)))
	b.WriteString(row("Client", val(s.ClientAddr)))
	b.WriteString(row("State", val(s.State)))
	label := s.DurationLabel
	if label == "" {
		label = "Duration"
	}
	dur := "-"
	if s.Duration > 0 {
		dur = formatDuration(s.Duration)
	}
	b.WriteString(row(label, dur))
	q := oneLine(s.Query, confirmQueryWidth)
	if q == "" {
		q = "-"
	}
	b.WriteString(row("Query", tview.Escape(q)))
	if s.Note != "" {
		b.WriteString(row("Context", val(s.Note)))
	}
	b.WriteString("\n")
	switch c.req.Action {
	case KillTerminate:
		b.WriteString(" [#FF5F5F]This ends the session and rolls back its open transaction.[-]\n")
	case KillCancel:
		b.WriteString(" [#808080]The query is stopped; the session stays connected.[-]\n")
	default:
		b.WriteString(" [#808080]The rule's action runs against this session.[-]\n")
	}
	b.WriteString("\n ")
	b.WriteString(button("No", c.focus == ButtonNo))
	b.WriteString("   ")
	b.WriteString(button("Yes", c.focus == ButtonYes))
	b.WriteString("\n\n [#808080]y yes   n/Esc no   Tab switch   Enter activates the focused button[-]\n")
	return b.String()
}

func button(label string, focused bool) string {
	if focused {
		return "[#000000:#00D7FF:b] " + label + " [-:-:-]"
	}
	return "[#D0D0D0:#303030:] " + label + " [-:-:-]"
}

// confirmHeight is the dialog's height in rows.
func confirmHeight(c *Confirm) int { return strings.Count(c.Text(), "\n") + 2 }

// newConfirmDialog builds the primitive for c: a bordered text pane centered in
// a transparent frame. keys receives every key press; it is the only thing
// that handles input while the dialog is open. The returned text view is the
// one to focus.
func newConfirmDialog(c *Confirm, keys func(*tcell.EventKey)) (frame tview.Primitive, text *tview.TextView) {
	text = tview.NewTextView().SetDynamicColors(true)
	text.SetBackgroundColor(tcell.ColorDefault)
	border := theme.ColorYellow
	if c.req.Action == KillTerminate {
		border = theme.ColorRed
	}
	text.SetBorder(true).SetBorderColor(border).SetTitle(" Confirm ").SetTitleColor(border)
	text.SetText(c.Text())
	text.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		keys(ev)
		return nil
	})

	row := tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(text, confirmWidth, 0, true).
		AddItem(nil, 0, 1, false)
	col := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(nil, 0, 1, false).
		AddItem(row, confirmHeight(c), 0, true).
		AddItem(nil, 0, 1, false)
	col.SetBackgroundColor(tcell.ColorDefault)
	return col, text
}
