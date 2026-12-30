package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
)

// startCapabilityCheck probes the connecting role once, off the UI goroutine,
// and shows a dismissable notice when features are degraded. A failed probe is
// ignored: it must never get in the way of the monitoring views.
func (a *App) startCapabilityCheck(ctx context.Context, src client.Source, gen uint64) {
	if src == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		caps, err := src.Capabilities(ctx)
		if err != nil {
			return
		}
		problems := caps.Problems()
		if len(problems) == 0 {
			return
		}
		a.ui.QueueUpdateDraw(func() {
			a.mu.Lock()
			current := a.gen == gen
			a.mu.Unlock()
			if current { // not for a session already switched away from
				a.showCapabilityNotice(problems)
			}
		})
	}()
}

// capabilityNoticeText renders the notice body: one line per limited feature
// and a pointer to `tusk doctor` for the exact remediation SQL.
func capabilityNoticeText(problems []client.Problem) string {
	var b strings.Builder
	b.WriteString("Limited privileges for this role:\n\n")
	for _, p := range problems {
		fmt.Fprintf(&b, "- %s\n", p.Impact)
	}
	b.WriteString("\nRun `tusk doctor` for the fix.")
	return b.String()
}

// showCapabilityNotice must run on the UI goroutine.
func (a *App) showCapabilityNotice(problems []client.Problem) {
	const page = "capability-notice"
	modal := tview.NewModal().
		SetText(capabilityNoticeText(problems)).
		AddButtons([]string{"Dismiss"}).
		SetDoneFunc(func(_ int, _ string) { a.popDetail(page) })
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail(page, modal)
}
