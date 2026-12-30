package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Transactions renders the open transactions and, in grey under them, the
// ones that have just ended.
type Transactions struct {
	// History is the statements seen in each transaction, which the QUERIES
	// column counts. Without one every transaction counts one.
	History *client.QueryHistory
	// Violated is the rule violation each backend is in, by PID.
	Violated map[int]rules.Violation
}

// The model finds the history rows and the sort orders by asserting these, so
// a method that drifted would lose them without a compile error.
var (
	_ HistoryRenderer[client.Transaction] = Transactions{}
	_ Sorter[client.Transaction]          = Transactions{}
)

// Header returns the columns.
func (Transactions) Header() model1.Header {
	return model1.Columns("PID", "USER", "*APP", "STATE", "TXN AGE", "Q AGE", "QUERIES", "LOCKS", "VIOLATIONS")
}

// Render fills row for an open transaction. The server's own backends are not
// shown.
func (r Transactions) Render(t client.Transaction, row *model1.Row) bool {
	if t.User == "(system)" {
		return false
	}

	pid := fmt.Sprintf("%d", t.PID)
	txnAge := FormatDuration(t.XactDuration)
	qAge := FormatDuration(t.QueryDuration)
	violation := ""
	if v, ok := r.Violated[t.PID]; ok {
		violation = v.RuleName + " " + ViolationIcon(v)
	}

	row.ID = txnKey(t)
	row.Add(theme.ColorFg, pid, t.User, t.App, t.State, txnAge, qAge, r.queryCount(t), fmt.Sprintf("%d", t.LockCount))
	row.Add(ViolationColor(r.Violated, t.PID), violation)
	// The counts and the violation are shown but are not searched.
	row.Match = []string{pid, t.User, t.App, t.State, txnAge, qAge}
	return true
}

// RenderHistory fills row for a transaction that has ended: what it was when
// it was last seen open.
func (r Transactions) RenderHistory(t client.Transaction, row *model1.Row) bool {
	if t.User == "(system)" {
		return false
	}

	pid := fmt.Sprintf("%d", t.PID)
	txnAge := FormatDuration(t.XactDuration)
	qAge := FormatDuration(t.QueryDuration)

	// The same identity it had while it was open, so the cursor follows a
	// transaction down into these rows when it ends.
	row.ID = txnKey(t)
	row.Add(theme.ColorDim,
		pid,
		t.User,
		t.App,
		"completed",
		txnAge,
		qAge,
		r.queryCount(t),
		fmt.Sprintf("%d", t.LockCount),
		"",
	)
	row.Match = []string{pid, t.User, t.App, "completed", txnAge, qAge}
	return true
}

// Less returns the order for the columns the table sorts by.
func (Transactions) Less(column string) func(a, b client.Transaction) bool {
	switch column {
	case "PID":
		return func(a, b client.Transaction) bool { return a.PID < b.PID }
	case "USER":
		return func(a, b client.Transaction) bool { return a.User < b.User }
	case "APP":
		return func(a, b client.Transaction) bool { return a.App < b.App }
	case "STATE":
		return func(a, b client.Transaction) bool { return a.State < b.State }
	case "TXN AGE":
		return func(a, b client.Transaction) bool { return a.XactDuration < b.XactDuration }
	case "Q AGE":
		return func(a, b client.Transaction) bool { return a.QueryDuration < b.QueryDuration }
	case "LOCKS":
		return func(a, b client.Transaction) bool { return a.LockCount < b.LockCount }
	}
	return nil
}

// txnKey is the identity of a row: the session and its transaction.
func txnKey(t client.Transaction) client.TargetKey {
	return client.TransactionTarget(t.ID(), t.XactStart).Key()
}

// queryCount is how many statements the transaction has been seen running.
// One that is open has run at least the one it is in.
func (r Transactions) queryCount(t client.Transaction) string {
	count := 1
	if r.History != nil {
		if entries := r.History.Get(t.PID, t.XactStart); len(entries) > 0 {
			count = len(entries)
		}
	}
	return fmt.Sprintf("%d", count)
}
