// Package dao reads resources: one accessor per resource, named after it.
// An accessor either asks the server (a Lister) or takes its rows out of the
// activity snapshots the shared poller already fetched (a Folder). Nothing
// above this package calls a client.Source list method for a table.
package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/watch"
)

// Lister reads a resource on demand.
type Lister[T any] interface {
	List(ctx context.Context) ([]T, error)
}

// ListFunc adapts a function to a Lister.
type ListFunc[T any] func(ctx context.Context) ([]T, error)

// List calls f.
func (f ListFunc[T]) List(ctx context.Context) ([]T, error) { return f(ctx) }

// Folder takes a resource out of the shared activity snapshots instead of
// asking the server itself.
type Folder[T any] interface {
	// Fold returns the snapshot's rows and, for a resource that tracks them,
	// the rows that have ended since. When the snapshot's fetch of this
	// resource failed it returns that error and keeps its state as it was: a
	// failed fetch is not proof that anything ended.
	Fold(snap watch.Snapshot) (rows, history []T, err error)
}
