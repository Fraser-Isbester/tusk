package dao

import (
	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Blocking takes the blocking forest out of the activity snapshots. The lock
// pairs say who waits on whom; the queries and transactions only say who those
// sessions are.
//
// It is not a Folder, because what it yields is not a list of rows. A
// model.Table filters, orders and renders a Folder's rows one by one, and a
// forest only becomes rows when a view walks it, which depends on that view's
// filter. So Forest stands in for Fold, and the view keeps the trees.
//
// It keeps state between snapshots and, like a Folder, has no lock of its own:
// the view that owns it calls it with its own lock held. The zero value is
// ready to use.
type Blocking struct {
	// The queries and transactions last fetched without error, each kept on
	// its own: a snapshot that lost one of them still gets the identity the one
	// before it had.
	queries []client.Query
	txns    []client.Transaction
}

// Forest folds one snapshot in and returns the roots of the forest it
// describes, in display order.
//
// Only a failed locks fetch is an error. The lock pairs are the edges, so
// without them there is nothing to build, and the caller keeps the forest it
// had. A failed queries or transactions fetch costs no more than the identity
// it would have added: the forest is built with the last good ones instead.
func (d *Blocking) Forest(snap watch.Snapshot) ([]*blocking.Node, error) {
	// Taken in before the locks are looked at: Query and Transaction answer
	// from the latest ones even while the forest on screen is a stale one.
	if snap.QueriesErr == nil {
		d.queries = snap.Queries
	}
	if snap.TransactionsErr == nil {
		d.txns = snap.Transactions
	}
	if snap.LocksErr != nil {
		return nil, snap.LocksErr
	}
	return blocking.BuildForest(snap.Locks, d.queries, d.txns), nil
}

// Query returns the session n stands for as the latest queries have it, or
// nil when they do not. A prepared transaction has no session. The result
// points into the snapshot, which is shared: do not change it.
func (d *Blocking) Query(n *blocking.Node) *client.Query {
	if n.Prepared {
		return nil
	}
	for i := range d.queries {
		if d.queries[i].PID == n.PID {
			return &d.queries[i]
		}
	}
	return nil
}

// Transaction returns the transaction n's session has open as the latest
// transactions have it, or nil when they do not. The result points into the
// snapshot, which is shared: do not change it.
func (d *Blocking) Transaction(n *blocking.Node) *client.Transaction {
	if n.Prepared {
		return nil
	}
	for i := range d.txns {
		if d.txns[i].PID == n.PID {
			return &d.txns[i]
		}
	}
	return nil
}
