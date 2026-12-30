package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Connections reads the server's connections, grouped.
type Connections struct{ src client.Source }

// NewConnections returns the accessor for connections on src.
func NewConnections(src client.Source) *Connections { return &Connections{src: src} }

// List returns one group per user, application and state, with the number of
// connections in it.
func (d *Connections) List(ctx context.Context) ([]client.ConnectionGroup, error) {
	return d.src.GetConnections(ctx)
}
