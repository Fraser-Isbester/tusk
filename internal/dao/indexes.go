package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Indexes reads index usage statistics.
type Indexes struct{ src client.Source }

// NewIndexes returns the accessor for indexes on src.
func NewIndexes(src client.Source) *Indexes { return &Indexes{src: src} }

// List returns every user index with its scan count and size.
func (d *Indexes) List(ctx context.Context) ([]client.IndexInfo, error) {
	return d.src.GetIndexes(ctx)
}
