package client

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// AfterConnect exposes the pool's connection hook to specs.
func (d *DB) AfterConnect(ctx context.Context, conn *pgx.Conn) error {
	return d.afterConnect(ctx, conn)
}

// SignalErrorForTest exposes signalError to the external test package.
var SignalErrorForTest = signalError
