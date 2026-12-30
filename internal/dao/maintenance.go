package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Maintenance reads the vacuum and freeze state of the server.
type Maintenance struct{ src client.Source }

var _ Getter[*client.MaintenanceStatus] = (*Maintenance)(nil)

// NewMaintenance returns the accessor for maintenance on src.
func NewMaintenance(src client.Source) *Maintenance { return &Maintenance{src: src} }

// Get returns the running jobs, the XID age of every database, the oldest
// xmin holders and the tables of the connected database.
func (d *Maintenance) Get(ctx context.Context) (*client.MaintenanceStatus, error) {
	return d.src.GetMaintenance(ctx)
}
