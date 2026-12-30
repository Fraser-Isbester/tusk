package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Replication reads the replication status of the server.
type Replication struct{ src client.Source }

var _ Getter[*client.ReplicationStatus] = (*Replication)(nil)

// NewReplication returns the accessor for replication on src.
func NewReplication(src client.Source) *Replication { return &Replication{src: src} }

// Get returns the server's walsenders and slots and, in recovery, what the
// standby reports about itself.
func (d *Replication) Get(ctx context.Context) (*client.ReplicationStatus, error) {
	return d.src.GetReplication(ctx)
}
