package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
)

// startCapabilityCheck probes the connecting role once, off the UI goroutine,
// and shows a dismissable notice when features are degraded. A failed probe is
// ignored: it must never get in the way of the monitoring views.
func (a *App) startCapabilityCheck() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		caps, err := a.db.Capabilities(ctx)
		if err != nil {
			return
		}
		problems := caps.Problems()
		if len(problems) == 0 {
			return
		}
		a.app.QueueUpdateDraw(func() { a.showCapabilityNotice(problems) })
	}()
}

// capabilityNoticeText renders the notice body: one line per limited feature
// and a pointer to `tusk doctor` for the exact remediation SQL.
func capabilityNoticeText(problems []db.Problem) string {
	var b strings.Builder
	b.WriteString("Limited privileges for this role:\n\n")
	for _, p := range problems {
		fmt.Fprintf(&b, "- %s\n", p.Impact)
	}
	b.WriteString("\nRun `tusk doctor` for the fix.")
	return b.String()
}

// showCapabilityNotice must run on the UI goroutine.
func (a *App) showCapabilityNotice(problems []db.Problem) {
	const page = "capability-notice"
	modal := tview.NewModal().
		SetText(capabilityNoticeText(problems)).
		AddButtons([]string{"Dismiss"}).
		SetDoneFunc(func(_ int, _ string) { a.popDetail(page) })
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail(page, modal)
}
