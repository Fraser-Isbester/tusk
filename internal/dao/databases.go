package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Databases reads the databases on the server.
type Databases struct{ src client.Source }

// NewDatabases returns the accessor for databases on src.
func NewDatabases(src client.Source) *Databases { return &Databases{src: src} }

// List returns every non-template database with its size and owner.
func (d *Databases) List(ctx context.Context) ([]client.DatabaseInfo, error) {
	return d.src.GetDatabases(ctx)
}
