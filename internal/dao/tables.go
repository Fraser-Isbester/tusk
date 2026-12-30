package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Tables reads per-table statistics.
type Tables struct{ src client.Source }

// NewTables returns the accessor for tables on src.
func NewTables(src client.Source) *Tables { return &Tables{src: src} }

// List returns every user table with its size, tuple counts, scans and last
// vacuum.
func (d *Tables) List(ctx context.Context) ([]client.TableInfo, error) {
	return d.src.GetTables(ctx)
}
