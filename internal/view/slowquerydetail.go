package view

import (
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/render"
)

// NewSlowQueryDetailView creates a split-pane detail page for one
// pg_stat_statements row: the statement's counters and shared-block stats above
// the full normalized query text. The page is a snapshot of the row as it was
// when it was opened; it does not refresh.
func NewSlowQueryDetailView(q client.SlowQuery, app UI, capturedAt time.Time) *DetailView {
	info := newTextPane("Statement")
	blocks := newTextPane("Shared Blocks")
	query := newTextPane("Query")

	renderSlowInfo(info, q, capturedAt)
	renderSlowBlocks(blocks, q)
	query.SetText(slowQueryText(q))

	top := tview.NewFlex().SetDirection(tview.FlexColumn).
		AddItem(info, 0, 1, false).
		AddItem(blocks, 0, 1, false)
	top.SetBackgroundColor(tcell.ColorDefault)

	layout := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(top, 10, 0, false).
		AddItem(query, 0, 1, true)
	layout.SetBackgroundColor(tcell.ColorDefault)

	setupPaneNav(layout, []borderedPrimitive{query, info, blocks}, app, nil)
	return &DetailView{
		Flex:    layout,
		copy:    func(record bool) (CopyPayload, error) { return SlowQueryPayload(q, record) },
		explain: func() (ExplainTarget, error) { return SlowQueryExplainTarget(q) },
	}
}

// slowQueryText is the query pane's content: the full normalized text, formatted
// and highlighted, or an explanation when the server withheld it.
func slowQueryText(q client.SlowQuery) string {
	if q.Restricted() {
		return "[#FFD700]" + client.InsufficientPrivilegeText + "[-]\n\n" +
			"[#D0D0D0]The server hides the text of statements run by other users unless the\n" +
			"connected role is a superuser or a member of pg_read_all_stats (or pg_monitor).\n" +
			"As a superuser, grant it with:\n\n" +
			"    GRANT pg_read_all_stats TO <the role tusk connects as>;[-]"
	}
	return highlightSQL(formatSQL(q.Query))
}

func renderSlowInfo(tv *tview.TextView, q client.SlowQuery, capturedAt time.Time) {
	var b strings.Builder
	b.WriteString(kvLine("Database", render.EscapeTags(render.OrDash(q.Database))))
	b.WriteString(kvLine("User", render.EscapeTags(render.OrDash(q.User))))
	if q.QueryID != 0 {
		b.WriteString(kvLine("Query ID", fmt.Sprintf("%d", q.QueryID)))
	} else {
		b.WriteString(kvLine("Query ID", "-"))
	}
	b.WriteString(kvLine("Calls", fmt.Sprintf("%d", q.Calls)))
	b.WriteString(kvLine("Total time", render.FormatMillis(q.TotalTime)))
	b.WriteString(kvLine("Mean time", render.FormatMillis(q.MeanTime)))
	b.WriteString(kvLine("Rows", fmt.Sprintf("%d", q.Rows)))
	if q.Calls > 0 {
		b.WriteString(kvLine("Rows / call", fmt.Sprintf("%d", q.Rows/q.Calls)))
	}
	b.WriteString(kvLine("As of", capturedAt.Format("15:04:05")))
	tv.SetText(b.String())
}

func renderSlowBlocks(tv *tview.TextView, q client.SlowQuery) {
	var b strings.Builder
	b.WriteString(kvLine("Hit", fmt.Sprintf("%d", q.SharedBlksHit)))
	b.WriteString(kvLine("Read", fmt.Sprintf("%d", q.SharedBlksRead)))
	b.WriteString(kvLine("Dirtied", fmt.Sprintf("%d", q.SharedBlksDirtied)))
	b.WriteString(kvLine("Written", fmt.Sprintf("%d", q.SharedBlksWritten)))
	if q.SharedBlksHit+q.SharedBlksRead > 0 {
		b.WriteString(kvLine("Hit ratio", fmt.Sprintf("%.1f%%", q.HitRatio()*100)))
	} else {
		b.WriteString(kvLine("Hit ratio", "-"))
	}
	tv.SetText(b.String())
}
