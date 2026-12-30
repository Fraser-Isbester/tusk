package view

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

// requestKill hands a request built from what the pane shows right now to the
// killer, or shows why it cannot be sent. show receives tview-tagged text and
// runs on the UI goroutine.
func requestKill(k *Killer, req KillRequest, err error, show func(string)) {
	switch {
	case err != nil:
		show(KillOutcome{Kind: KillRefused, Message: err.Error()}.Markup())
	case k == nil:
		show(KillOutcome{Kind: KillRefused, Message: "cancel and terminate are not available here"}.Markup())
	default:
		k.Request(req, func(o KillOutcome) { show(o.Markup()) })
	}
}

func durationColor(d time.Duration) string {
	switch {
	case d >= 30*time.Second:
		return "#FF5F5F"
	case d >= time.Second:
		return "#FFD700"
	default:
		return "#00D700"
	}
}

func kvLine(label, value string) string {
	return fmt.Sprintf("[#D78700]%-16s[-] [white]%s[-]\n", label+":", value)
}

func kvLineColored(label, value, color string) string {
	return fmt.Sprintf("[#D78700]%-16s[-] [%s]%s[-]\n", label+":", color, value)
}

var (
	sqlKeywordRe = regexp.MustCompile(`(?i)\b(SELECT|FROM|WHERE|JOIN|ON|AND|OR|INSERT|UPDATE|DELETE|SET|INTO|VALUES|GROUP\s+BY|ORDER\s+BY|LIMIT|BEGIN|COMMIT|ROLLBACK|CREATE|ALTER|DROP|AS|LEFT|RIGHT|INNER|OUTER|HAVING|DISTINCT|UNION|CASE|WHEN|THEN|ELSE|END|NOT|IN|EXISTS|IS|NULL|TRUE|FALSE|LIKE|BETWEEN|WITH|RECURSIVE|RETURNING)\b`)
	sqlStringRe  = regexp.MustCompile(`'[^']*'`)
	sqlNumberRe  = regexp.MustCompile(`\b\d+\b`)
	sqlCommentRe = regexp.MustCompile(`(--[^\n]*|/\*.*?\*/)`)
)

func highlightSQL(sql string) string {
	// A color tag inside a grapheme (before a combining mark, between \r and
	// \n) splits it, and tview then drops or repeats characters. A token that
	// starts or ends inside one still claims its region, so nothing inside it
	// gets colored by a later pass, but it stays uncolored itself.
	boundary := map[int]bool{0: true}
	for g, off := uniseg.NewGraphemes(sql), 0; g.Next(); {
		off += len(g.Str())
		boundary[off] = true
	}

	type region struct{ start, end int }
	var regions []region
	overlaps := func(s, e int) bool {
		for _, r := range regions {
			if s < r.end && e > r.start {
				return true
			}
		}
		return false
	}
	type replacement struct {
		start, end int
		tag        string
	}
	var repls []replacement
	claim := func(m []int, tag string) {
		if overlaps(m[0], m[1]) {
			return
		}
		regions = append(regions, region{m[0], m[1]})
		if boundary[m[0]] && boundary[m[1]] {
			repls = append(repls, replacement{m[0], m[1], tag})
		}
	}
	for _, m := range sqlCommentRe.FindAllStringIndex(sql, -1) {
		claim(m, "[#585858]")
	}
	for _, m := range sqlStringRe.FindAllStringIndex(sql, -1) {
		claim(m, "[#00D700]")
	}
	for _, m := range sqlKeywordRe.FindAllStringIndex(sql, -1) {
		claim(m, "[#5F87FF]")
	}
	for _, m := range sqlNumberRe.FindAllStringIndex(sql, -1) {
		claim(m, "[#FFD700]")
	}
	sort.Slice(repls, func(i, j int) bool { return repls[i].start < repls[j].start })

	// Every piece of query text is escaped, so bracketed literals such as
	// '[red]' or '["a"]' render verbatim instead of parsing as tags.
	var b strings.Builder
	pos := 0
	for _, r := range repls {
		b.WriteString(escapeTags(sql[pos:r.start]))
		b.WriteString(r.tag)
		b.WriteString(escapeTags(sql[r.start:r.end]))
		b.WriteString("[-]")
		pos = r.end
	}
	b.WriteString(escapeTags(sql[pos:]))
	return b.String()
}

// escapeTags makes s render verbatim wherever tview parses tags (dynamic-color
// text views and table cells). Each grapheme that starts with '[' is followed
// by "[:]", a tag that sets nothing: the '[' can't open a tag because the next
// byte is '[', and "[:]" itself is consumed as a no-op. Stepping by grapheme,
// as tview does, keeps a combining mark after '[' attached to it. tview.Escape
// is not enough here: it only covers style-tag characters, so URL tags like
// '[:::https://x]', and text that already looks like an escaped tag, still
// lose characters.
func escapeTags(s string) string {
	if !strings.Contains(s, "[") {
		return s
	}
	var (
		b     strings.Builder
		c     string
		state = -1
	)
	for s != "" {
		c, s, _, state = uniseg.StepString(s, state)
		b.WriteString(c)
		if c[0] == '[' { // tview only reads a tag from a grapheme starting with '['.
			b.WriteString("[:]")
		}
	}
	return b.String()
}

func mergeComments(query string) client.SQLComment {
	var merged client.SQLComment
	for _, stmt := range strings.Split(query, ";") {
		c := client.ParseSQLComment(strings.TrimSpace(stmt))
		if c.App != "" {
			merged.App = c.App
		}
		if c.Route != "" {
			merged.Route = c.Route
		}
		if c.Controller != "" {
			merged.Controller = c.Controller
		}
		if c.Action != "" {
			merged.Action = c.Action
		}
		if c.Framework != "" {
			merged.Framework = c.Framework
		}
	}
	return merged
}

// formatSQL adds line breaks before major SQL clauses for readable display.
var sqlClauseRe = regexp.MustCompile(`(?i)\b(SELECT|FROM|WHERE|JOIN|LEFT JOIN|RIGHT JOIN|INNER JOIN|OUTER JOIN|CROSS JOIN|ON|AND|OR|ORDER BY|GROUP BY|HAVING|LIMIT|OFFSET|VALUES|SET|INTO|RETURNING|UNION|EXCEPT|INTERSECT|BEGIN|COMMIT|ROLLBACK)\b`)

func formatSQL(sql string) string {
	// Protect string literals from being split
	type span struct{ start, end int }
	stringMatches := sqlStringRe.FindAllStringIndex(sql, -1)
	literals := make([]span, 0, len(stringMatches))
	for _, m := range stringMatches {
		literals = append(literals, span{m[0], m[1]})
	}
	inLiteral := func(pos int) bool {
		for _, l := range literals {
			if pos >= l.start && pos < l.end {
				return true
			}
		}
		return false
	}

	matches := sqlClauseRe.FindAllStringIndex(sql, -1)
	if len(matches) == 0 {
		return sql
	}

	var b strings.Builder
	last := 0
	for i, m := range matches {
		if inLiteral(m[0]) {
			continue
		}
		// Don't break before the very first keyword
		if i == 0 && m[0] == 0 {
			continue
		}
		// Write everything before this keyword
		b.WriteString(strings.TrimRight(sql[last:m[0]], " \t"))
		keyword := strings.ToUpper(strings.TrimSpace(sql[m[0]:m[1]]))
		// Indent sub-clauses
		switch keyword {
		case "AND", "OR", "ON":
			b.WriteString("\n  " + keyword)
		default:
			b.WriteString("\n" + keyword)
		}
		last = m[1]
	}
	b.WriteString(sql[last:])
	return b.String()
}

func newTextPane(title string) *tview.TextView {
	tv := tview.NewTextView().
		SetDynamicColors(true).
		SetScrollable(true).
		SetWordWrap(true)
	tv.SetBackgroundColor(tcell.ColorDefault)
	tv.SetBorder(true).SetBorderColor(theme.ColorBorderActive).SetTitle(" " + title + " ").SetTitleColor(theme.ColorLogo)
	return tv
}

type kv struct{ k, v string }

func renderTwoColumns(b *strings.Builder, left, right []kv) {
	rows := len(left)
	if len(right) > rows {
		rows = len(right)
	}
	for i := 0; i < rows; i++ {
		leftStr := ""
		if i < len(left) {
			leftStr = fmt.Sprintf("[#D78700]%-16s[-] %s", left[i].k+":", left[i].v)
		}
		rightStr := ""
		if i < len(right) {
			rightStr = fmt.Sprintf("[#00D7FF]%-14s[-] [white]%s[-]", right[i].k+":", right[i].v)
		}
		if rightStr != "" {
			leftVisual := tview.TaggedStringWidth(leftStr)
			pad := 45 - leftVisual
			if pad < 2 {
				pad = 2
			}
			b.WriteString(leftStr + strings.Repeat(" ", pad) + rightStr + "\n")
		} else {
			b.WriteString(leftStr + "\n")
		}
	}
}

// DetailView is a detail page: a split-pane layout plus a way to stop its
// background refresh. Stop is safe to call repeatedly and on views that never
// started a refresh.
type DetailView struct {
	*tview.Flex
	stop func()
	copy func(record bool) (CopyPayload, error) // see Copyable; nil when the page has nothing to copy
	// explain names the page's statement for the e key; nil when it has none.
	explain func() (ExplainTarget, error)
}

// Stop ends the page's background refresh, if any.
func (d *DetailView) Stop() {
	if d.stop != nil {
		d.stop()
	}
}

// Navigator is a callback for pushing detail pages onto the app's view stack.
type Navigator func(name string, detail tview.Primitive)

// borderedPrimitive is any tview primitive that supports border coloring.
type borderedPrimitive interface {
	tview.Primitive
	SetBorderColor(tcell.Color) *tview.Box
	SetInputCapture(func(*tcell.EventKey) *tcell.EventKey) *tview.Box
}

// setupPaneNav adds Tab/Shift-Tab navigation between focusable panes.
// extraKeys is an optional handler for additional keys (c/t/q/Esc) — called
// if the event isn't consumed by tab navigation.
func setupPaneNav(layout *tview.Flex, panes []borderedPrimitive, app UI, extraKeys func(*tcell.EventKey) *tcell.EventKey) {
	idx := new(int)
	updateFocus := func() {
		for i, p := range panes {
			if i == *idx {
				p.SetBorderColor(theme.ColorLogo)
			} else {
				p.SetBorderColor(theme.ColorBorderActive)
			}
		}
		app.SetFocus(panes[*idx])
	}

	layout.SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
		switch evt.Key() {
		case tcell.KeyTab:
			*idx = (*idx + 1) % len(panes)
			updateFocus()
			return nil
		case tcell.KeyBacktab:
			*idx = (*idx - 1 + len(panes)) % len(panes)
			updateFocus()
			return nil
		}
		if extraKeys != nil {
			return extraKeys(evt)
		}
		return evt
	})

	updateFocus()
}

// ---------------------------------------------------------------------------
// Query Detail
// ---------------------------------------------------------------------------

// NewQueryDetailView creates a split-pane detail view for a query.
func NewQueryDetailView(q client.Query, dbConn client.Source, poller watch.Feed, history *client.QueryHistory, app UI, engine *rules.Engine, k *Killer, nav Navigator) *DetailView {
	info := newTextPane("Info")
	query := newTextPane("Query")
	activityTable := newTablePane("Activity")

	middle := tview.NewFlex().SetDirection(tview.FlexColumn).
		AddItem(query, 0, 2, false).
		AddItem(activityTable, 0, 1, false)
	middle.SetBackgroundColor(tcell.ColorDefault)

	layout := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(info, 10, 0, false).
		AddItem(middle, 0, 1, true)
	layout.SetBackgroundColor(tcell.ColorDefault)

	var statusMsg string
	var actItems map[int]activityItem

	// cur is the latest state of the query shown; y and Y copy from it. Both
	// run on the UI goroutine, as does renderAll.
	cur := q
	copyFn := func(record bool) (CopyPayload, error) { return QueryPayload(cur, record) }
	explainFn := func() (ExplainTarget, error) { return QueryExplainTarget(cur) }

	renderAll := func(q client.Query) {
		cur = q
		renderQueryInfo(info, q, statusMsg)
		query.SetText(highlightSQL(formatSQL(q.QueryText)))
		actItems = renderActivityTable(activityTable, q.ID(), poller, engine)
	}

	activityTable.SetSelectedFunc(func(row, col int) {
		handleActivitySelect(row, actItems, q.ID(), activityTable, dbConn, poller, app, engine, k, nav, func(msg string) {
			statusMsg = msg
			renderAll(cur)
		})
	})

	renderAll(q)

	if q.State == "completed" {
		setupPaneNav(layout, []borderedPrimitive{info, query, activityTable}, app, nil)
		return &DetailView{Flex: layout, copy: copyFn, explain: explainFn}
	}

	pid := q.PID
	backendStart := q.BackendStart
	done := make(chan struct{})
	var closeOnce sync.Once
	stopRefresh := func() { closeOnce.Do(func() { close(done) }) }

	snaps, unsubscribe := poller.Subscribe()
	go func() {
		defer unsubscribe()
		for {
			select {
			case snap, ok := <-snaps:
				if !ok {
					return
				}
				if snap.QueriesErr != nil {
					continue
				}
				found := false
				for _, updated := range snap.Queries {
					if updated.PID == pid && updated.BackendStart.Equal(backendStart) {
						app.QueueUpdateDraw(func() { renderAll(updated) })
						found = true
						break
					}
				}
				if !found {
					gone := q
					gone.State = "ended"
					app.QueueUpdateDraw(func() { renderAll(gone) })
					stopRefresh()
					return
				}
			case <-done:
				return
			}
		}
	}()

	setupPaneNav(layout, []borderedPrimitive{info, query, activityTable}, app, func(evt *tcell.EventKey) *tcell.EventKey {
		switch evt.Rune() {
		case 'c', 't':
			// Built from the query on screen now, on the UI goroutine: the view
			// re-renders the backend's current query, which may differ from the
			// one it opened on. Both are pinned to that statement, so a session
			// that has moved on is neither canceled nor terminated.
			build := CancelQueryRequest
			if evt.Rune() == 't' {
				build = TerminateQueryRequest
			}
			req, err := build(cur)
			requestKill(k, req, err, func(msg string) {
				statusMsg = msg
				renderAll(cur)
			})
			return nil
		case 'q':
			stopRefresh()
		}
		if evt.Key() == tcell.KeyEscape {
			stopRefresh()
		}
		return evt
	})

	return &DetailView{Flex: layout, stop: stopRefresh, copy: copyFn, explain: explainFn}
}

func renderQueryInfo(tv *tview.TextView, q client.Query, statusMsg string) {
	var b strings.Builder
	if statusMsg != "" {
		b.WriteString(statusMsg + "\n")
	}

	var left []kv
	left = append(left, kv{"PID", fmt.Sprintf("%d", q.PID)})
	left = append(left, kv{"User", q.User})
	left = append(left, kv{"Application", q.App})
	left = append(left, kv{"Backend Type", q.BackendType})
	if q.Database != "" {
		left = append(left, kv{"Database", q.Database})
	}
	if q.ClientAddr != "" {
		left = append(left, kv{"Client", q.ClientAddr})
	}
	left = append(left, kv{"State", q.State})
	if q.WaitEventType != "" || q.WaitEvent != "" {
		w := q.WaitEventType
		if q.WaitEvent != "" {
			w += ":" + q.WaitEvent
		}
		left = append(left, kv{"Wait Event", w})
	}
	left = append(left, kv{"Duration", fmt.Sprintf("[%s]%s[-]", durationColor(q.Duration), formatDuration(q.Duration))})
	left = append(left, kv{"Statements", fmt.Sprintf("%d", countStatements(q.QueryText))})
	if q.QueryID != 0 {
		qhash := fmt.Sprintf("%x", uint64(q.QueryID)) //nolint:gosec // display-only hex truncation
		if len(qhash) > 8 {
			qhash = qhash[:8]
		}
		left = append(left, kv{"QHASH", qhash})
	}
	if q.BlockedBy > 0 {
		left = append(left, kv{"Blocked By", fmt.Sprintf("PID %d", q.BlockedBy)})
	}

	// Right column: SQLcommenter tags
	comment := mergeComments(q.QueryText)
	if q.Comment.App != "" && comment.App == "" {
		comment.App = q.Comment.App
	}
	if q.Comment.Route != "" && comment.Route == "" {
		comment.Route = q.Comment.Route
	}
	if q.Comment.Controller != "" && comment.Controller == "" {
		comment.Controller = q.Comment.Controller
	}
	if q.Comment.Action != "" && comment.Action == "" {
		comment.Action = q.Comment.Action
	}
	if q.Comment.Framework != "" && comment.Framework == "" {
		comment.Framework = q.Comment.Framework
	}

	var right []kv
	if comment.App != "" {
		right = append(right, kv{"app", comment.App})
	}
	if comment.Route != "" {
		right = append(right, kv{"route", comment.Route})
	}
	if comment.Controller != "" {
		right = append(right, kv{"controller", comment.Controller})
	}
	if comment.Action != "" {
		right = append(right, kv{"action", comment.Action})
	}
	if comment.Framework != "" {
		right = append(right, kv{"framework", comment.Framework})
	}

	renderTwoColumns(&b, left, right)
	tv.SetText(b.String())
}

// ---------------------------------------------------------------------------
// Transaction Detail
// ---------------------------------------------------------------------------

// newTablePane creates a bordered, selectable table pane for detail views.
func newTablePane(title string) *tview.Table {
	t := tview.NewTable().SetSelectable(true, false).SetFixed(1, 0).SetSelectedStyle(theme.SelectedStyle)
	t.SetBackgroundColor(tcell.ColorDefault)
	t.SetBorder(true).SetBorderColor(theme.ColorBorderActive).SetTitle(" " + title + " ").SetTitleColor(theme.ColorLogo)
	return t
}

// NewTransactionDetailView creates a split-pane detail view for a transaction.
// The main pane shows all queries executed in this transaction (from history).
func NewTransactionDetailView(t client.Transaction, dbConn client.Source, poller watch.Feed, history *client.QueryHistory, app UI, engine *rules.Engine, k *Killer, nav Navigator) *DetailView {
	info := newTextPane("Info")
	queriesTable := newTablePane("Queries")
	activityTable := newTablePane("Activity")

	middle := tview.NewFlex().SetDirection(tview.FlexColumn).
		AddItem(queriesTable, 0, 2, false).
		AddItem(activityTable, 0, 1, false)
	middle.SetBackgroundColor(tcell.ColorDefault)

	layout := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(info, 10, 0, false).
		AddItem(middle, 0, 1, true)
	layout.SetBackgroundColor(tcell.ColorDefault)

	var histEntries []client.QueryHistoryEntry
	var actItems map[int]activityItem
	var statusMsg string
	cur := t
	copyFn := func(record bool) (CopyPayload, error) { return TransactionPayload(cur, record) }
	explainFn := func() (ExplainTarget, error) { return TransactionExplainTarget(cur) }

	renderAll := func(t client.Transaction) {
		cur = t
		renderTxnInfo(info, t, statusMsg)
		histEntries = renderTxnQueriesTable(queriesTable, t, history)
		actItems = renderActivityTable(activityTable, t.ID(), poller, engine)
	}

	renderAll(t)

	activityTable.SetSelectedFunc(func(row, col int) {
		handleActivitySelect(row, actItems, t.ID(), activityTable, dbConn, poller, app, engine, k, nav, func(msg string) {
			statusMsg = msg
			renderAll(cur)
		})
	})

	// Enter on a query row → push a query detail page
	queriesTable.SetSelectedFunc(func(row, col int) {
		idx := row - 1
		if idx < 0 || idx >= len(histEntries) || nav == nil {
			return
		}
		e := histEntries[idx]
		q := client.Query{
			ResourceBase: client.ResourceBase{
				PID: t.PID, User: t.User, App: t.App, State: e.State, Database: t.Database,
			},
			QueryText: e.Query,
		}
		detail := NewQueryDetailView(q, dbConn, poller, nil, app, engine, k, nav)
		nav("query-detail", detail)
	})

	pid := t.PID
	xactStart := t.XactStart
	done := make(chan struct{})
	var closeOnce sync.Once
	stopRefresh := func() { closeOnce.Do(func() { close(done) }) }

	snaps, unsubscribe := poller.Subscribe()
	go func() {
		defer unsubscribe()
		for {
			select {
			case snap, ok := <-snaps:
				if !ok {
					return
				}
				if snap.TransactionsErr != nil {
					continue
				}
				found := false
				for _, updated := range snap.Transactions {
					if updated.PID == pid && updated.XactStart.Equal(xactStart) {
						app.QueueUpdateDraw(func() { renderAll(updated) })
						found = true
						break
					}
				}
				if !found {
					// PID is gone — mark as terminated
					gone := t
					gone.State = "ended"
					app.QueueUpdateDraw(func() { renderAll(gone) })
					stopRefresh()
					return
				}
			case <-done:
				return
			}
		}
	}()

	setupPaneNav(layout, []borderedPrimitive{info, queriesTable, activityTable}, app, func(evt *tcell.EventKey) *tcell.EventKey {
		switch evt.Rune() {
		case 't':
			// Pinned to the transaction on screen now: a session that has begun
			// another one since is not terminated.
			req, err := TerminateTransactionRequest(cur)
			requestKill(k, req, err, func(msg string) {
				statusMsg = msg
				renderAll(cur)
			})
			return nil
		case 'q':
			stopRefresh()
		}
		if evt.Key() == tcell.KeyEscape {
			stopRefresh()
		}
		return evt
	})

	return &DetailView{Flex: layout, stop: stopRefresh, copy: copyFn, explain: explainFn}
}

func renderTxnInfo(tv *tview.TextView, t client.Transaction, statusMsg string) {
	var b strings.Builder
	if statusMsg != "" {
		b.WriteString(statusMsg + "\n")
	}
	var left []kv
	left = append(left, kv{"PID", fmt.Sprintf("%d", t.PID)})
	left = append(left, kv{"User", t.User})
	left = append(left, kv{"Application", t.App})
	left = append(left, kv{"Backend Type", t.BackendType})
	if t.Database != "" {
		left = append(left, kv{"Database", t.Database})
	}
	left = append(left, kv{"State", t.State})
	left = append(left, kv{"Txn Age", fmt.Sprintf("[%s]%s[-]", durationColor(t.XactDuration), formatDuration(t.XactDuration))})
	left = append(left, kv{"Last Query Age", fmt.Sprintf("[%s]%s[-]", durationColor(t.QueryDuration), formatDuration(t.QueryDuration))})
	left = append(left, kv{"Lock Count", fmt.Sprintf("%d", t.LockCount)})
	renderTwoColumns(&b, left, nil)
	tv.SetText(b.String())
}

// renderTxnQueriesTable populates a table with transaction query history.
// Returns the history entries for use by selection handlers.
func renderTxnQueriesTable(table *tview.Table, t client.Transaction, history *client.QueryHistory) []client.QueryHistoryEntry {
	sel, _ := table.GetSelection()
	table.Clear()

	headers := []string{"TIME", "QUERY"}
	for col, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if col == 1 {
			cell.SetExpansion(1)
		}
		table.SetCell(0, col, cell)
	}

	if history == nil {
		table.SetTitle(" Current Query ")
		table.SetCell(1, 0, tview.NewTableCell("").SetTextColor(theme.ColorDim))
		table.SetCell(1, 1, tview.NewTableCell(escapeTags(truncate(t.QueryText, 120))).SetTextColor(theme.ColorFg).SetExpansion(1))
		return nil
	}

	entries := history.Get(t.PID, t.XactStart)
	if len(entries) == 0 {
		table.SetTitle(" Current Query ")
		table.SetCell(1, 0, tview.NewTableCell("").SetTextColor(theme.ColorDim))
		table.SetCell(1, 1, tview.NewTableCell(escapeTags(truncate(t.QueryText, 120))).SetTextColor(theme.ColorFg).SetExpansion(1))
		return nil
	}

	table.SetTitle(fmt.Sprintf(" Queries (%d) ", len(entries)))

	for i, e := range entries {
		row := i + 1
		ts := e.Timestamp.Format("15:04:05.000")
		color := theme.ColorDim
		if i == len(entries)-1 {
			color = theme.ColorLogo
		}
		table.SetCell(row, 0, tview.NewTableCell(ts).SetTextColor(theme.ColorDim))
		table.SetCell(row, 1, tview.NewTableCell(escapeTags(truncate(e.Query, 120))).SetTextColor(color).SetExpansion(1))
	}

	if sel > 0 && sel < table.GetRowCount() {
		table.Select(sel, 0)
	}

	return entries
}

// ---------------------------------------------------------------------------
// Activity Pane (shared by query and transaction detail)
// ---------------------------------------------------------------------------

type activityKind int

const (
	actLockPID   activityKind = iota // navigate to this backend
	actViolation                     // manually fire the action
	actEvent                         // informational, no action
)

type activityItem struct {
	kind        activityKind
	backend     client.BackendID // for actLockPID: the session to navigate to
	violationID uint64           // for actViolation: the violation the row shows
}

// renderActivityTable populates the activity table and returns a row→item map.
// The map key is the table row number, the value is the item data.
func renderActivityTable(table *tview.Table, id client.BackendID, poller watch.Feed, engine *rules.Engine) map[int]activityItem {
	sel, _ := table.GetSelection()
	table.Clear()
	rowMap := make(map[int]activityItem)
	row := 0

	// Lock context, from the latest shared snapshot; omitted if none yet or
	// the locks fetch failed.
	if snap, ok := poller.Latest(); ok && snap.LocksErr == nil {
		var blockedBy []client.Lock
		var blocking []client.Lock
		for _, l := range snap.Locks {
			if l.BlockedID().Equal(id) {
				blockedBy = append(blockedBy, l)
			}
			if l.BlockingID().Equal(id) {
				blocking = append(blocking, l)
			}
		}
		if len(blockedBy) > 0 || len(blocking) > 0 {
			table.SetCell(row, 0, tview.NewTableCell("LOCKS").
				SetTextColor(theme.ColorTableHeader).SetAttributes(tcell.AttrBold).SetSelectable(false))
			table.SetCell(row, 1, tview.NewTableCell("").SetSelectable(false))
			row++

			for _, l := range blockedBy {
				q := l.BlockingQuery
				if len(q) > 50 {
					q = q[:47] + "..."
				}
				table.SetCell(row, 0, tview.NewTableCell(
					fmt.Sprintf("→ blocked by PID %d (%s)", l.BlockingPID, l.BlockingApp)).
					SetTextColor(theme.ColorRed))
				table.SetCell(row, 1, tview.NewTableCell(q).SetTextColor(theme.ColorDim).SetExpansion(1))
				rowMap[row] = activityItem{kind: actLockPID, backend: l.BlockingID()}
				row++
			}
			for _, l := range blocking {
				table.SetCell(row, 0, tview.NewTableCell(
					fmt.Sprintf("→ blocking PID %d (%s)", l.BlockedPID, l.BlockedApp)).
					SetTextColor(theme.ColorYellow))
				table.SetCell(row, 1, tview.NewTableCell("").SetExpansion(1))
				rowMap[row] = activityItem{kind: actLockPID, backend: l.BlockedID()}
				row++
			}

			table.SetCell(row, 0, tview.NewTableCell("").SetSelectable(false))
			row++
		}
	}

	// Violations
	if engine != nil {
		violations := engine.RecentViolations()
		var matching []rules.Violation
		for _, v := range violations {
			if v.Target.Backend.Equal(id) {
				matching = append(matching, v)
			}
		}
		if len(matching) > 0 {
			table.SetCell(row, 0, tview.NewTableCell("VIOLATIONS").
				SetTextColor(theme.ColorTableHeader).SetAttributes(tcell.AttrBold).SetSelectable(false))
			table.SetCell(row, 1, tview.NewTableCell("").SetSelectable(false))
			row++

			for _, v := range matching {
				hint := ""
				switch {
				case engine.ReadOnly() && (v.ActionName == "cancel" || v.ActionName == "terminate"):
					hint = "[#808080] read-only: " + v.ActionName + " not sent[-]"
				case v.DryRun:
					hint = "[#00D700] ⏎ fire action[-]"
				}
				table.SetCell(row, 0, tview.NewTableCell("→ "+v.RuleName).
					SetTextColor(theme.ColorLabel).SetAttributes(tcell.AttrBold))
				table.SetCell(row, 1, tview.NewTableCell(hint).SetExpansion(1))

				rowMap[row] = activityItem{
					kind:        actViolation,
					violationID: v.ID(),
				}
				row++

				for _, evt := range v.Events {
					ts := evt.Time.Format("15:04:05.000")
					color := theme.ColorDim
					switch evt.Kind {
					case rules.EventDetected, rules.EventSkipped:
						color = theme.ColorYellow
					case rules.EventAction:
						color = theme.ColorLabel
					case rules.EventSent:
						color = theme.ColorRed
					case rules.EventError:
						color = theme.ColorRed
					}
					table.SetCell(row, 0, tview.NewTableCell("  "+ts).SetTextColor(theme.ColorDim).SetSelectable(false))
					table.SetCell(row, 1, tview.NewTableCell(evt.Message).SetTextColor(color).SetExpansion(1).SetSelectable(false))
					row++
				}
			}
		}
	}

	if row == 0 {
		table.SetCell(0, 0, tview.NewTableCell("No activity").
			SetTextColor(theme.ColorDim).SetSelectable(false))
	}

	// Restore selection
	if sel > 0 && sel < table.GetRowCount() {
		table.Select(sel, 0)
	}

	return rowMap
}

// handleActivitySelect processes Enter on an activity table row.
// report shows ManualAction's result to the user; it runs on the UI goroutine.
func handleActivitySelect(row int, items map[int]activityItem, id client.BackendID, table *tview.Table, dbConn client.Source, poller watch.Feed, app UI, engine *rules.Engine, k *Killer, nav Navigator, report func(string)) {
	item, ok := items[row]
	if !ok {
		return
	}

	switch item.kind {
	case actLockPID:
		if nav == nil {
			return
		}
		snap, ok := poller.Latest()
		if !ok || snap.QueriesErr != nil {
			return
		}
		for _, q := range snap.Queries {
			if q.ID().Equal(item.backend) {
				detail := NewQueryDetailView(q, dbConn, poller, nil, app, engine, k, nav)
				nav("query-detail", detail)
				return
			}
		}
	case actViolation:
		if engine == nil {
			return
		}
		vid := item.violationID
		after := func(msg string) {
			renderActivityTable(table, id, poller, engine)
			if report != nil {
				report(msg)
			}
		}
		// A cancel or terminate is shown to the person first, as captured now
		// from the violation on screen. The engine is then asked to fire
		// exactly that action on exactly that target.
		if v, found := engine.Violation(vid); found {
			if req, kills := ViolationRequest(v); kills {
				if k == nil {
					after("cancel and terminate are not available here")
					return
				}
				k.RequestAction(req, func() string {
					return engine.ManualActionExpecting(vid, string(req.Action), req.Target)
				}, after, func(msg string) { engine.NoteSkipped(vid, msg) })
				return
			}
		}
		go func() {
			result := engine.ManualAction(vid)
			poller.Refresh()
			app.QueueUpdateDraw(func() { after(result) })
		}()
	}
}

// ---------------------------------------------------------------------------
// Lock Detail
// ---------------------------------------------------------------------------

// NewLockDetailView creates a split-pane detail view for a lock.
func NewLockDetailView(l client.Lock, k *Killer) *DetailView {
	meta := newTextPane("Lock Info")
	blocked := newTextPane(fmt.Sprintf("Blocked (PID %d)", l.BlockedPID))
	blocker := newTextPane(fmt.Sprintf("Blocker (PID %d)", l.BlockingPID))

	var mb strings.Builder
	mb.WriteString(kvLine("Lock Type", l.LockType))
	mb.WriteString(kvLine("Mode", l.Mode))
	mb.WriteString(kvLineColored("Wait Time", formatDuration(l.WaitDuration), durationColor(l.WaitDuration)))
	mb.WriteString(kvLine("Blocked PID", fmt.Sprintf("%d", l.BlockedPID)))
	mb.WriteString(kvLine("Blocker PID", fmt.Sprintf("%d", l.BlockingPID)))
	metaText := mb.String()
	meta.SetText(metaText)

	var bl strings.Builder
	bl.WriteString(kvLine("User", l.BlockedUser))
	bl.WriteString(kvLine("App", l.BlockedApp))
	bl.WriteString(kvLine("Backend Type", l.BlockedBackendType))
	bl.WriteString("\n" + highlightSQL(formatSQL(l.BlockedQuery)) + "\n")
	blocked.SetText(bl.String())

	var bk strings.Builder
	bk.WriteString(kvLine("User", l.BlockingUser))
	bk.WriteString(kvLine("App", l.BlockingApp))
	bk.WriteString(kvLine("Backend Type", l.BlockingBackendType))
	bk.WriteString("\n" + highlightSQL(formatSQL(l.BlockingQuery)) + "\n")
	blocker.SetText(bk.String())

	queries := tview.NewFlex().SetDirection(tview.FlexColumn).
		AddItem(blocked, 0, 1, false).
		AddItem(blocker, 0, 1, false)
	queries.SetBackgroundColor(tcell.ColorDefault)

	layout := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(meta, 7, 0, false).
		AddItem(queries, 0, 1, true)
	layout.SetBackgroundColor(tcell.ColorDefault)

	layout.SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
		if evt.Rune() == 't' {
			// The blocker named on screen, pinned to the transaction it held the
			// lock in when this snapshot was taken.
			req, err := TerminateBlockerRequest(l)
			requestKill(k, req, err, func(msg string) { meta.SetText(msg + "\n" + metaText) })
			return nil
		}
		return evt
	})

	return &DetailView{Flex: layout, copy: func(bool) (CopyPayload, error) { return LockPayload(l), nil }}
}

// ---------------------------------------------------------------------------
// Table Detail
// ---------------------------------------------------------------------------

// NewTableDetailView creates a detail view for a table, loading data asynchronously.
func NewTableDetailView(schema, name string, dbConn client.Source, app UI) *tview.Flex {
	meta := newTextPane("Table Info")
	columns := newTextPane("Columns")
	indexes := newTextPane("Indexes")

	meta.SetText(fmt.Sprintf("[#808080]Loading %s.%s...[-]", schema, name))

	colsAndIdx := tview.NewFlex().SetDirection(tview.FlexColumn).
		AddItem(columns, 0, 2, false).
		AddItem(indexes, 0, 1, false)
	colsAndIdx.SetBackgroundColor(tcell.ColorDefault)

	layout := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(meta, 12, 0, false).
		AddItem(colsAndIdx, 0, 1, true)
	layout.SetBackgroundColor(tcell.ColorDefault)

	go func() {
		detail, err := dbConn.GetTableDetail(context.Background(), schema, name)
		if err != nil {
			app.QueueUpdateDraw(func() {
				meta.SetText(fmt.Sprintf("[#FF5F5F]Error: %s[-]", err.Error()))
			})
			return
		}
		app.QueueUpdateDraw(func() {
			renderTableMeta(meta, detail)
			renderTableColumns(columns, detail)
			renderTableIndexes(indexes, detail)
		})
	}()

	return layout
}

func renderTableMeta(tv *tview.TextView, d *client.TableDetail) {
	var b strings.Builder
	b.WriteString(kvLine("Table", fmt.Sprintf("%s.%s", d.Schema, d.Name)))
	b.WriteString(kvLine("Size", formatSize(d.TotalSize)))
	b.WriteString(kvLine("Rows", fmt.Sprintf("%d", d.LiveTuples)))
	var deadPct float64
	total := d.LiveTuples + d.DeadTuples
	if total > 0 {
		deadPct = float64(d.DeadTuples) / float64(total) * 100
	}
	b.WriteString(kvLine("Dead Tuples", fmt.Sprintf("%d (%.1f%%)", d.DeadTuples, deadPct)))
	b.WriteString(kvLine("Seq Scans", fmt.Sprintf("%d", d.SeqScan)))
	b.WriteString(kvLine("Idx Scans", fmt.Sprintf("%d", d.IdxScan)))
	b.WriteString(kvLine("Last Vacuum", timeAgo(d.LastVacuum)))
	b.WriteString(kvLine("Last AutoVac", timeAgo(d.LastAutoVacuum)))
	b.WriteString(kvLine("Last Analyze", timeAgo(d.LastAnalyze)))
	tv.SetText(b.String())
}

func renderTableColumns(tv *tview.TextView, d *client.TableDetail) {
	var b strings.Builder
	fmt.Fprintf(&b, "[#D78700]%-20s %-16s %-8s %-6s %s[-]\n", "NAME", "TYPE", "NULL", "PK", "DEFAULT")
	for _, c := range d.Columns {
		nullable := "NO"
		if c.Nullable {
			nullable = "YES"
		}
		pk := ""
		if c.IsPrimary {
			pk = "\u2713"
		}
		defVal := c.Default
		if len(defVal) > 30 {
			defVal = defVal[:27] + "..."
		}
		fmt.Fprintf(&b, "[white]%-20s %-16s %-8s %-6s %s[-]\n", c.Name, c.DataType, nullable, pk, defVal)
	}
	tv.SetText(b.String())
}

func renderTableIndexes(tv *tview.TextView, d *client.TableDetail) {
	if len(d.Indexes) == 0 {
		tv.SetText("[#808080]No indexes[-]")
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[#D78700]%-30s %10s %10s[-]\n", "NAME", "SCANS", "SIZE")
	for _, idx := range d.Indexes {
		fmt.Fprintf(&b, "[white]%-30s %10d %10s[-]\n", idx.IndexName, idx.Scans, formatSize(idx.Size))
	}
	tv.SetText(b.String())
}
