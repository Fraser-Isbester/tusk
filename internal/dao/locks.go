package dao

import (
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Locks takes the blocked/blocking pairs out of the activity snapshots.
type Locks struct{}

// Fold returns the snapshot's lock pairs. Locks keep no history.
func (Locks) Fold(snap watch.Snapshot) (rows, history []client.Lock, err error) {
	if snap.LocksErr != nil {
		return nil, nil, snap.LocksErr
	}
	return snap.Locks, nil, nil
}
