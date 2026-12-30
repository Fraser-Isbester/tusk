package dao

import (
	"slices"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Transactions takes the open transactions out of the activity snapshots and
// keeps the ones that have ended since, so the list can go on showing them for
// a while. The zero value is ready to use.
//
// It has no lock of its own: the table that folds the snapshots calls it with
// its lock held, and reads the history it hands back under the same lock.
type Transactions struct {
	// open is the previous snapshot's transactions by PID, which the next
	// snapshot is held against.
	open      map[int]client.Transaction
	completed []client.Transaction // oldest first
}

// Fold returns the snapshot's transactions and the ones that have ended: the
// latest keptCompleted of them, oldest first.
func (d *Transactions) Fold(snap watch.Snapshot) (rows, history []client.Transaction, err error) {
	if snap.TransactionsErr != nil {
		return nil, nil, snap.TransactionsErr
	}
	// The table sorts its rows in place; copy so the snapshot shared with other
	// consumers is never reordered.
	rows = slices.Clone(snap.Transactions)

	// A transaction is followed by its session's PID alone: it has ended when
	// the PID is gone, and one that gave way to the session's next transaction
	// between two snapshots is not noticed.
	open := make(map[int]client.Transaction)
	for _, t := range rows {
		open[t.PID] = t
	}
	for pid, prev := range d.open {
		if _, still := open[pid]; !still && prev.User != "(system)" {
			prev.State = "completed"
			d.completed = append(d.completed, prev)
		}
	}
	if len(d.completed) > keptCompleted {
		d.completed = d.completed[len(d.completed)-keptCompleted:]
	}
	d.open = open
	return rows, d.completed, nil
}
