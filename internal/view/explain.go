package view

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v2"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/render"
)

// Explainer plans a statement. *client.DB implements it; specs substitute a fake.
type Explainer interface {
	Explain(ctx context.Context, req client.ExplainRequest) (*client.ExplainResult, error)
	// ExplainPrivileged reports whether tusk's role could run programs on the
	// server, in which case planning needs the person's confirmation. On
	// error the answer is true.
	ExplainPrivileged(ctx context.Context) (bool, error)
}

// ExplainTarget is what the e key hands to the explain page: the request and
// a line saying what is being explained.
type ExplainTarget struct {
	Req   client.ExplainRequest
	Title string
}

// Explainable is implemented by the views and detail pages that can name a
// statement to explain. The error says why there is none.
type Explainable interface {
	ExplainTarget() (ExplainTarget, error)
}

// ErrNothingToExplain is the answer on a row without a statement.
var ErrNothingToExplain = errors.New("no statement to explain here")

// activityTarget builds the target for pg_stat_activity text. An idle session
// shows the last statement it ran, which is what gets planned.
func activityTarget(sql, database, state string, pid int) (ExplainTarget, error) {
	if strings.TrimSpace(sql) == "" {
		return ExplainTarget{}, ErrNothingToExplain
	}
	title := fmt.Sprintf("PID %d", pid)
	if state != "" && state != "active" {
		title += " (" + state + ": its last statement)"
	}
	return ExplainTarget{
		Req:   client.ExplainRequest{SQL: sql, Database: database, Source: client.FromActivity},
		Title: title,
	}, nil
}

// QueryExplainTarget is the statement of an active query.
func QueryExplainTarget(q client.Query) (ExplainTarget, error) {
	return activityTarget(q.QueryText, q.Database, q.State, q.PID)
}

// TransactionExplainTarget is a transaction's current (or last) statement.
func TransactionExplainTarget(t client.Transaction) (ExplainTarget, error) {
	return activityTarget(t.QueryText, t.Database, t.State, t.PID)
}

// SlowQueryExplainTarget is a pg_stat_statements row. Its text is normalized,
// with $n placeholders, and is never cut at track_activity_query_size.
func SlowQueryExplainTarget(s client.SlowQuery) (ExplainTarget, error) {
	if s.Restricted() {
		return ExplainTarget{}, errors.New("the server hides this statement's text (needs pg_read_all_stats)")
	}
	if strings.TrimSpace(s.Query) == "" {
		return ExplainTarget{}, ErrNothingToExplain
	}
	title := "pg_stat_statements"
	if s.QueryID != 0 {
		title += fmt.Sprintf(" query %d", s.QueryID)
	}
	return ExplainTarget{
		Req:   client.ExplainRequest{SQL: s.Query, Database: s.Database, Source: client.FromStatements},
		Title: title,
	}, nil
}

// ExplainTarget implements Explainable for the selected query.
func (v *Queries) ExplainTarget() (ExplainTarget, error) {
	q, ok := v.SelectedQuery()
	if !ok {
		return ExplainTarget{}, ErrNothingSelected
	}
	return QueryExplainTarget(q)
}

// ExplainTarget implements Explainable for the selected transaction.
func (v *Transactions) ExplainTarget() (ExplainTarget, error) {
	t, ok := v.SelectedTransaction()
	if !ok {
		return ExplainTarget{}, ErrNothingSelected
	}
	return TransactionExplainTarget(t)
}

// ExplainTarget implements Explainable for the selected statement.
func (v *SlowQueries) ExplainTarget() (ExplainTarget, error) {
	q, ok := v.SelectedQuery()
	if !ok {
		return ExplainTarget{}, ErrNothingSelected
	}
	return SlowQueryExplainTarget(q)
}

// ExplainTarget implements Explainable for a detail page.
func (d *DetailView) ExplainTarget() (ExplainTarget, error) {
	if d.explain == nil {
		return ExplainTarget{}, ErrNothingToExplain
	}
	return d.explain()
}

// explainFooter is shown under every plan. It states what was and was not
// done, and the risk that remains. The README says the same.
const explainFooter = "[#808080]Plain EXPLAIN: the statement is planned, not run (no ANALYZE), in a read-only transaction that is rolled back, with short timeouts. " +
	"But planning evaluates functions, including ones not visible in the statement (index predicates, defaults, generated columns, constraints, views, RLS), and they can call volatile code. " +
	"A read-only transaction does not stop COPY ... TO PROGRAM or other effects outside the transaction, so EXPLAIN can run arbitrary code with tusk's privileges. " +
	"It also takes locks. Read-only profiles allow it.[-]"

// ExplainConfirmText is what the confirmation asks a privileged role. probeErr
// is the failure to check the role, if that is why the question is asked.
func ExplainConfirmText(probeErr error) string {
	if probeErr != nil {
		return "Tusk could not check this role's privileges, so it assumes the worst.\n\n" + explainConfirmRisk
	}
	return explainConfirmRisk
}

const explainConfirmRisk = "Planning can run functions that are not in the statement, with this role's privileges, " +
	"and this role is a superuser or can run server programs. EXPLAIN may execute arbitrary code on the database server.\n\n" +
	"Explain anyway?"

// NewExplainView builds the explain page for target: the statement above, the
// plan below, and a footer with what the plan is and is not. The plan is
// fetched in the background; the page shows "Planning..." until it arrives and
// shows a refusal or an error inline, never a popup. Stop cancels a fetch in
// flight. y copies the plan, Y the statement, plan and context.
//
// confirmed says the person has just been asked about the risk and agreed;
// it applies to this page only and is never remembered.
func NewExplainView(target ExplainTarget, ex Explainer, app UI, confirmed bool) *DetailView {
	target.Req.ConfirmedRisk = confirmed
	stmt := newTextPane("Statement")
	plan := newTextPane("Plan")
	plan.SetWordWrap(false)
	footer := tview.NewTextView().SetDynamicColors(true).SetWordWrap(true)
	footer.SetBackgroundColor(tcell.ColorDefault)

	layout := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(stmt, 0, 1, false).
		AddItem(plan, 0, 2, true).
		AddItem(footer, 8, 0, false)
	layout.SetBackgroundColor(tcell.ColorDefault)

	// state is read by the copy hooks and written by render, both on the UI
	// goroutine.
	var (
		res     *client.ExplainResult
		message string // refusal or error text, when there is no plan
	)

	stmt.SetTitle(" Statement: " + target.Title + " ")
	stmt.SetText(highlightSQL(formatSQL(target.Req.SQL)))
	plan.SetText("[#808080]Planning...[-]")
	footer.SetText(explainFooter)

	render := func(r *client.ExplainResult, err error) {
		res = r
		if err != nil {
			message = explainErrorText(err)
			plan.SetTitle(" Not explained ")
			plan.SetText(message)
			footer.SetText(explainFooter)
			return
		}
		stmt.SetText(highlightSQL(formatSQL(r.Statement)))
		title := " Plan "
		if r.Generic {
			title = " Plan (generic: parameters unbound) "
		}
		plan.SetTitle(title)
		plan.SetText(highlightPlan(r.Plan))
		plan.ScrollToBeginning()
		footer.SetText(explainFooter + "\n" + explainContext(r))
	}

	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	stop := func() { once.Do(cancel) }

	go func() {
		r, err := ex.Explain(ctx, target.Req)
		if ctx.Err() != nil {
			return // the page was closed
		}
		app.QueueUpdateDraw(func() { render(r, err) })
	}()

	setupPaneNav(layout, []borderedPrimitive{plan, stmt}, app, func(evt *tcell.EventKey) *tcell.EventKey {
		if evt.Key() == tcell.KeyEscape || evt.Rune() == 'q' {
			stop()
		}
		return evt
	})

	copyFn := func(record bool) (CopyPayload, error) {
		if res == nil {
			if message != "" {
				return CopyPayload{}, errors.New("no plan: " + plainText(message))
			}
			return CopyPayload{}, errors.New("the plan is not ready yet")
		}
		if !record {
			return CopyPayload{Text: res.Plan, What: "plan"}, nil
		}
		return recordPayload([]field{
			{"Database", res.Database},
			{"Role", res.Role},
			{"Search path", res.SearchPath},
			{"Server", client.VersionString(res.ServerVersion)},
			{"Generic plan", fmt.Sprintf("%t", res.Generic)},
			{"Statement", res.Statement},
			{"Plan", res.Plan},
		}), nil
	}

	return &DetailView{Flex: layout, stop: stop, copy: copyFn}
}

// explainContext tells which role and search_path the plan was made under, as
// the original session may have used others.
func explainContext(r *client.ExplainResult) string {
	return fmt.Sprintf("[#FFD700]Planned as role %s, search_path %s, database %s on Postgres %s. The session that ran the statement may have used a different role or search_path.[-]",
		render.EscapeTags(r.Role), render.EscapeTags(r.SearchPath), render.EscapeTags(r.Database), client.VersionString(r.ServerVersion))
}

// explainErrorText words a refusal or a failure for the plan pane. A refusal
// (this tool decided not to ask) is explained as is; a server error is
// classified by SQLSTATE and shows its code, never the server's message, which
// may quote the statement.
func explainErrorText(err error) string {
	var ref *client.ExplainRefusal
	if errors.As(err, &ref) {
		return "[#FFD700]Not explained[-]\n\n" + render.EscapeTags(ref.Message)
	}
	p := health.ClassifyPlan(err)
	text := "[#FF5F5F]" + render.EscapeTags(p.Message) + "[-]"
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code != "" {
		text += "\n\n[#808080]SQLSTATE " + render.EscapeTags(pgErr.Code) + "[-]"
	}
	return text
}

var (
	// "  ->  Seq Scan on t  (cost=0.00..1.20 rows=20 width=36)"
	planNodeRe = regexp.MustCompile(`^(\s*(?:->\s+)?)(.*?)(\s+\(cost=.*)?$`)
	// "  Filter: (id = 3)"
	planLabelRe = regexp.MustCompile(`^(\s*)([A-Z][A-Za-z ]*?):(\s.*|)$`)
)

// highlightPlan colors a text plan lightly: node names bold, cost figures
// grey, property labels amber. Every piece goes through escapeTags first, so a
// plan can never inject a tview tag.
func highlightPlan(plan string) string {
	var b strings.Builder
	for i, line := range strings.Split(plan, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		if m := planLabelRe.FindStringSubmatch(line); m != nil && !strings.Contains(line, "(cost=") {
			b.WriteString(m[1] + "[#D78700]" + render.EscapeTags(m[2]) + ":[-]" + render.EscapeTags(m[3]))
			continue
		}
		m := planNodeRe.FindStringSubmatch(line)
		if m == nil || m[2] == "" {
			b.WriteString(render.EscapeTags(line))
			continue
		}
		b.WriteString(m[1] + "[#00D7FF::b]" + render.EscapeTags(m[2]) + "[-:-:-]")
		if m[3] != "" {
			b.WriteString("[#808080]" + render.EscapeTags(m[3]) + "[-]")
		}
	}
	return b.String()
}
