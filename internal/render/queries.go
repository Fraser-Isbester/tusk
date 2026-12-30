package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Queries renders the running queries and, in grey under them, the ones that
// have just finished.
type Queries struct {
	// User, when set, limits the table to that role's queries.
	User string
	// Violated is the rule violation each backend is in, by PID.
	Violated map[int]rules.Violation
}

// The model finds the history rows and the sort orders by asserting these, so
// a method that drifted would lose them without a compile error.
var (
	_ HistoryRenderer[client.Query] = Queries{}
	_ Sorter[client.Query]          = Queries{}
)

// Header returns the columns.
func (Queries) Header() model1.Header {
	return model1.Columns("PID", "USER", "*APP", "QHASH", "STATE", "*WAIT", "DURATION", "STMTS", "BLOCKED", "RULES")
}

// Render fills row for a running query. The server's own backends and the
// sessions that are not running a statement are not shown, nor is anyone
// else's query when User is set.
func (r Queries) Render(q client.Query, row *model1.Row) bool {
	if q.User == "(system)" || q.State != "active" {
		return false
	}
	if r.User != "" && q.User != r.User {
		return false
	}

	pid := fmt.Sprintf("%d", q.PID)
	wait := q.WaitEventType
	if q.WaitEvent != "" {
		wait += ":" + q.WaitEvent
	}
	duration := queryDuration(q)
	blocked := ""
	if q.BlockedBy > 0 {
		blocked = fmt.Sprintf("%d", q.BlockedBy)
	}
	rule := ""
	if v, ok := r.Violated[q.PID]; ok {
		rule = v.RuleName + " " + ViolationIcon(v)
	}

	row.ID = queryKey(q)
	row.Add(theme.ColorFg, pid, q.User, q.App)
	row.Add(theme.ColorDim, queryHash(q))
	row.Add(theme.ColorFg, q.State, wait, duration, fmt.Sprintf("%d", CountStatements(q.QueryText)), blocked)
	row.Add(ViolationColor(r.Violated, q.PID), rule)
	// The database has no column but is searched; the hash, the counts and the
	// rule are shown but are not.
	row.Match = []string{pid, q.User, q.App, q.Database, q.State, wait, duration}
	return true
}

// RenderHistory fills row for a query that has finished: what it was when it
// was last seen running, with nothing in the columns only a live one has.
func (r Queries) RenderHistory(q client.Query, row *model1.Row) bool {
	if r.User != "" && q.User != r.User {
		return false
	}

	pid := fmt.Sprintf("%d", q.PID)
	// The same identity it had while it ran, so the cursor follows a query
	// down into these rows when it finishes.
	row.ID = queryKey(q)
	row.Add(theme.ColorDim,
		pid,
		q.User,
		q.App,
		queryHash(q),
		"completed",
		"",
		queryDuration(q),
		fmt.Sprintf("%d", CountStatements(q.QueryText)),
		"",
		"",
	)
	row.Match = []string{pid, q.User, q.App, q.Database, "completed"}
	return true
}

// Less returns the order for the columns the table sorts by.
func (Queries) Less(column string) func(a, b client.Query) bool {
	switch column {
	case "PID":
		return func(a, b client.Query) bool { return a.PID < b.PID }
	case "USER":
		return func(a, b client.Query) bool { return a.User < b.User }
	case "APP":
		return func(a, b client.Query) bool { return a.App < b.App }
	case "STATE":
		return func(a, b client.Query) bool { return a.State < b.State }
	case "DURATION":
		return func(a, b client.Query) bool { return a.Duration < b.Duration }
	case "WAIT":
		return func(a, b client.Query) bool {
			return a.WaitEventType+a.WaitEvent < b.WaitEventType+b.WaitEvent
		}
	}
	return nil
}

// queryKey is the identity of a row: the session and the statement.
func queryKey(q client.Query) client.TargetKey {
	return client.QueryTarget(q.ID(), q.QueryStart).Key()
}

// queryHash is the first eight hex digits of the query id, or nothing when
// the server did not compute one.
func queryHash(q client.Query) string {
	if q.QueryID == 0 {
		return ""
	}
	hash := fmt.Sprintf("%x", uint64(q.QueryID)) //nolint:gosec // display-only hex truncation
	if len(hash) > 8 {
		hash = hash[:8]
	}
	return hash
}

// queryDuration is how long the query has run, or nothing when the server
// reported no time at all.
func queryDuration(q client.Query) string {
	if q.Duration <= 0 {
		return ""
	}
	return FormatDuration(q.Duration)
}
