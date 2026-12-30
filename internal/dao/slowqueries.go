package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// SlowQueries reads statement statistics from pg_stat_statements.
type SlowQueries struct{ src client.Source }

// NewSlowQueries returns the accessor for slow queries on src.
func NewSlowQueries(src client.Source) *SlowQueries { return &SlowQueries{src: src} }

// List returns the statements that have taken the most total time. On a
// server without pg_stat_statements it fails with a *client.ExtensionError,
// which is not a failed connection: the server answered.
func (d *SlowQueries) List(ctx context.Context) ([]client.SlowQuery, error) {
	return d.src.GetSlowQueries(ctx)
}
