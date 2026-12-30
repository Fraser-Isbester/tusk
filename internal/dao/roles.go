package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Roles reads the server's roles.
type Roles struct{ src client.Source }

// NewRoles returns the accessor for roles on src.
func NewRoles(src client.Source) *Roles { return &Roles{src: src} }

// List returns every role with its key privileges and connection limit.
func (d *Roles) List(ctx context.Context) ([]client.RoleInfo, error) {
	return d.src.GetRoles(ctx)
}
