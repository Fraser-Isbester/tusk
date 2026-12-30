package rules

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Source is the read-only slice of the database that rule evaluation needs.
// It deliberately has no signaling methods: code that takes a Source (the
// `tusk rules test` command, previews) cannot cancel or terminate a backend.
// *client.DB satisfies it.
type Source interface {
	GetActiveQueries(ctx context.Context) ([]client.Query, error)
	GetTransactions(ctx context.Context) ([]client.Transaction, error)
	GetLocks(ctx context.Context) ([]client.Lock, error)
}

// FetchSnapshot reads one Snapshot from src, the same three reads the TUI and
// tuskd perform each tick. The first error aborts the fetch.
func FetchSnapshot(ctx context.Context, src Source) (Snapshot, error) {
	queries, err := src.GetActiveQueries(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	txns, err := src.GetTransactions(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	locks, err := src.GetLocks(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Queries: queries, Transactions: txns, Locks: locks}, nil
}
