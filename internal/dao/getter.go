package dao

import "context"

// Getter reads a resource that is one object rather than a list of rows: the
// replication or maintenance status of the server, which a view lays out
// over several tables.
type Getter[T any] interface {
	Get(ctx context.Context) (T, error)
}
