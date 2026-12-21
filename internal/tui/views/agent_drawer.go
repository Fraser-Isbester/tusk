package views

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/agent"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

const agentTurnTimeout = 30 * time.Second

// AgentDrawer is the docked side/takeover TUI panel for the built-in Postgres
// troubleshooting agent.
type AgentDrawer struct {
	root       *tview.Flex
	header     *tview.TextView
	transcript *tview.TextView
	input      *tview.InputField

	sess     *agent.Session
	ui       UI
	readOnly bool

	mu       sync.Mutex
	busy     bool
	onClose  func()
	onToggle func()
}

// NewAgentDrawer builds a new AgentDrawer bound to sess.
func NewAgentDrawer(sess *agent.Session, ui UI, readOnly bool) *AgentDrawer {
	d := &AgentDrawer{
		sess:     sess,
		ui:       ui,
		readOnly: readOnly,
	}

	d.header = tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	d.header.SetBackgroundColor(theme.ColorHeaderBg)

	d.transcript = tview.NewTextView().
		SetDynamicColors(true).
		SetScrollable(true).
		SetWrap(true)
	d.transcript.SetBorderPadding(0, 0, 1, 1)

	d.input = tview.NewInputField().
		SetLabel(" > ").
		SetLabelColor(theme.ColorAccent).
		SetFieldBackgroundColor(tcell.ColorDefault).
		SetFieldTextColor(theme.ColorFg).
		SetPlaceholder("Ask about queries, locks, vacuum... (Esc close, Ctrl-Y resize)")

	d.input.SetDoneFunc(func(key tcell.Key) {
		switch key {
		case tcell.KeyEnter:
			text := strings.TrimSpace(d.input.GetText())
			if text == "" {
				return
			}
			d.input.SetText("")
			d.submit(text)
		case tcell.KeyEscape:
			if d.onClose != nil {
				d.onClose()
			}
		}
	})

	d.root = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(d.header, 1, 0, false).
		AddItem(d.transcript, 0, 1, false).
		AddItem(d.input, 1, 0, true)
	d.root.SetBorder(true).
		SetBorderColor(theme.ColorBorderActive).
		SetTitle(" Agent (Ctrl-Y) ")

	d.root.SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
		switch evt.Key() {
		case tcell.KeyCtrlY:
			if d.onToggle != nil {
				d.onToggle()
			}
			return nil
		case tcell.KeyEscape:
			if d.onClose != nil {
				d.onClose()
			}
			return nil
		case tcell.KeyRune:
			// Single-key y/n approval when a pending action is awaiting confirmation
			// and the user has not started typing a message.
			if d.sess != nil && d.sess.Pending() != nil && d.input.GetText() == "" {
				switch evt.Rune() {
				case 'y', 'Y':
					d.approvePending()
					return nil
				case 'n', 'N':
					d.denyPending()
					return nil
				}
			}
		}
		return evt
	})

	d.Refresh()
	return d
}

// Primitive returns the root tview primitive for layout embedding.
func (d *AgentDrawer) Primitive() tview.Primitive { return d.root }

// InputField returns the drawer's text input primitive for focus management.
func (d *AgentDrawer) InputField() *tview.InputField { return d.input }

// Session returns the underlying agent session.
func (d *AgentDrawer) Session() *agent.Session { return d.sess }

// ReadOnly reports whether the drawer's session is read-only.
func (d *AgentDrawer) ReadOnly() bool { return d.readOnly }

// SetOnClose registers the callback invoked when the user presses Esc.
func (d *AgentDrawer) SetOnClose(fn func()) { d.onClose = fn }

// SetOnToggle registers the callback invoked when the user presses Ctrl-Y.
func (d *AgentDrawer) SetOnToggle(fn func()) { d.onToggle = fn }

// modeBadge returns the colored [SAFETY], [AUTO], or [DANGER] badge.
func (d *AgentDrawer) modeBadge() string {
	if d.sess == nil {
		return "[#000000:#00D7FF:b] " + tview.Escape("[SAFETY]") + " [-:-:-]"
	}
	switch d.sess.Mode() {
	case agent.ModeAuto:
		return "[#000000:#00D700:b] " + tview.Escape("[AUTO]") + " [-:-:-]"
	case agent.ModeDanger:
		return "[#FFFFFF:#FF5F5F:b] " + tview.Escape("[DANGER]") + " [-:-:-]"
	default:
		return "[#000000:#00D7FF:b] " + tview.Escape("[SAFETY]") + " [-:-:-]"
	}
}

// Refresh redraws the header and transcript from the agent session state.
func (d *AgentDrawer) Refresh() {
	roBadge := ""
	if d.readOnly {
		roBadge = " [#000000:#FFD700:b] " + tview.Escape("[RO]") + " [-:-:-]"
	}
	d.mu.Lock()
	busy := d.busy
	d.mu.Unlock()
	busyStr := ""
	if busy {
		busyStr = " [#FFD700]thinking...[-]"
	}
	d.header.SetText(fmt.Sprintf(" %s%s%s", d.modeBadge(), roBadge, busyStr))

	var b strings.Builder
	if d.sess == nil {
		b.WriteString("[#808080]Agent session unavailable.[-]\n")
	} else {
		entries := d.sess.Entries()
		if len(entries) == 0 {
			b.WriteString("[#808080]Built-in Postgres troubleshooting agent (offline mode).[-]\n")
			b.WriteString("[#808080]Try: \"show active queries\", \"blocking tree\", \"maintenance status\"[-]\n")
		}
		for _, e := range entries {
			text := tview.Escape(e.Text)
			switch e.Role {
			case agent.RoleUser:
				fmt.Fprintf(&b, "[#00D7FF::b]You:[-:-:-] %s\n\n", text)
			case agent.RoleAssistant:
				fmt.Fprintf(&b, "[#00D700::b]Agent:[-:-:-] %s\n\n", text)
			case agent.RoleTool:
				color := "#808080"
				if e.IsError {
					color = "#FF5F5F"
				}
				fmt.Fprintf(&b, "[%s][tool:%s] %s[-]\n\n", color, tview.Escape(e.ToolName), text)
			default:
				fmt.Fprintf(&b, "[#FFD700]%s[-]\n\n", text)
			}
		}
		if p := d.sess.Pending(); p != nil {
			fmt.Fprintf(&b, "[#FFD700::b]Approval required:[-:-:-] %s (%s)\n", tview.Escape(p.Call.Name), tview.Escape(p.Reason))
			b.WriteString("[#FFD700]Press [::b]y[-::-] to approve or [::b]n[-::-] to deny.[-]\n")
		}
	}
	d.transcript.SetText(b.String())
	d.transcript.ScrollToEnd()
}

func (d *AgentDrawer) submit(text string) {
	if d.sess == nil {
		return
	}
	if strings.HasPrefix(text, "/mode ") {
		arg := strings.TrimSpace(strings.TrimPrefix(text, "/mode "))
		if m, ok := agent.ParseMode(arg); ok {
			d.sess.SetMode(m)
			d.Refresh()
			return
		}
	}
	if d.sess.Pending() != nil {
		switch strings.ToLower(text) {
		case "y", "yes":
			d.approvePending()
			return
		case "n", "no":
			d.denyPending()
			return
		}
	}

	d.mu.Lock()
	if d.busy {
		d.mu.Unlock()
		return
	}
	d.busy = true
	d.mu.Unlock()
	d.Refresh()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), agentTurnTimeout)
		defer cancel()
		_, _ = d.sess.Send(ctx, text)
		d.mu.Lock()
		d.busy = false
		d.mu.Unlock()
		if d.ui != nil {
			d.ui.QueueUpdateDraw(d.Refresh)
		}
	}()
}

func (d *AgentDrawer) approvePending() {
	if d.sess == nil {
		return
	}
	d.mu.Lock()
	if d.busy {
		d.mu.Unlock()
		return
	}
	d.busy = true
	d.mu.Unlock()
	d.Refresh()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), agentTurnTimeout)
		defer cancel()
		_, _ = d.sess.ApprovePending(ctx)
		d.mu.Lock()
		d.busy = false
		d.mu.Unlock()
		if d.ui != nil {
			d.ui.QueueUpdateDraw(d.Refresh)
		}
	}()
}

func (d *AgentDrawer) denyPending() {
	if d.sess == nil {
		return
	}
	_ = d.sess.DenyPending()
	d.Refresh()
}
