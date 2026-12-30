package dao

import (
	"slices"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// keptCompleted is how many ended rows a list goes on showing.
const keptCompleted = 20

// Queries takes the backends out of the activity snapshots and keeps the
// queries that have finished since, so the list can go on showing them for a
// while. The zero value is ready to use.
//
// It has no lock of its own: the table that folds the snapshots calls it with
// its lock held, and reads the history it hands back under the same lock.
type Queries struct {
	// active is the previous snapshot's running queries by PID, which the next
	// snapshot is held against.
	active    map[int]client.Query
	completed []client.Query // oldest first
}

// Fold returns the snapshot's backends and the queries that have finished:
// the latest keptCompleted of them, oldest first.
func (d *Queries) Fold(snap watch.Snapshot) (rows, history []client.Query, err error) {
	if snap.QueriesErr != nil {
		return nil, nil, snap.QueriesErr
	}
	// The table sorts its rows in place; copy so the snapshot shared with other
	// consumers is never reordered.
	rows = slices.Clone(snap.Queries)

	// Only a running statement is followed, and by its session's PID alone: a
	// session that went idle has finished its query just as one that
	// disconnected has, and a statement that gave way to the session's next
	// one between two snapshots is not noticed.
	active := make(map[int]client.Query)
	for _, q := range rows {
		if q.State == "active" {
			active[q.PID] = q
		}
	}
	for pid, prev := range d.active {
		if _, running := active[pid]; !running && prev.User != "(system)" {
			prev.State = "completed"
			d.completed = append(d.completed, prev)
		}
	}
	if len(d.completed) > keptCompleted {
		d.completed = d.completed[len(d.completed)-keptCompleted:]
	}
	d.active = active
	return rows, d.completed, nil
}
