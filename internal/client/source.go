package client

import "context"

// Source is everything the rest of tusk reads from, or does to, a monitored
// server. *DB is the PostgreSQL implementation; the views, the poller, the
// rules engine and the session all depend on this interface rather than the
// concrete pool, so a different source (a fake in specs, the simulated server
// behind --demo) drops in without forking any of them.
type Source interface {
	// Activity: what the poller snapshots on every tick.
	GetActiveQueries(ctx context.Context) ([]Query, error)
	GetTransactions(ctx context.Context) ([]Transaction, error)
	GetLocks(ctx context.Context) ([]Lock, error)

	// Server: the header and the slower list views.
	GetServerInfo(ctx context.Context) (*ServerInfo, error)
	GetDatabaseStats(ctx context.Context) (*DatabaseStats, error)
	GetConnections(ctx context.Context) ([]ConnectionGroup, error)
	GetTables(ctx context.Context) ([]TableInfo, error)
	GetTableDetail(ctx context.Context, schema, name string) (*TableDetail, error)
	GetIndexes(ctx context.Context) ([]IndexInfo, error)
	GetDatabases(ctx context.Context) ([]DatabaseInfo, error)
	GetRoles(ctx context.Context) ([]RoleInfo, error)
	GetSlowQueries(ctx context.Context) ([]SlowQuery, error)
	GetReplication(ctx context.Context) (*ReplicationStatus, error)
	GetReplicationSlots(ctx context.Context) ([]ReplicationSlot, error)
	GetMaintenance(ctx context.Context) (*MaintenanceStatus, error)
	Explain(ctx context.Context, req ExplainRequest) (*ExplainResult, error)
	// ExplainPrivileged reports whether the role could run programs on the
	// server, in which case planning needs the person's confirmation.
	ExplainPrivileged(ctx context.Context) (bool, error)

	// Actions on backends, pinned to the session (and transaction or query)
	// they were decided on; see Target. Both refuse with ErrReadOnly on a
	// read-only source.
	CancelQueryByID(ctx context.Context, t Target) error
	TerminateBackendByID(ctx context.Context, t Target) error
	// ReadOnly reports whether the source refuses to signal backends.
	ReadOnly() bool

	// What the kill guards need: role flags, and tusk's own connections.
	RoleAttributes(ctx context.Context) ([]RoleAttr, error)
	OwnBackend(pid int) bool
	// Capabilities reports what the connected role may see and signal.
	Capabilities(ctx context.Context) (Capabilities, error)

	// ListDatabases names the databases on the server that accept connections
	// (the :db picker).
	ListDatabases(ctx context.Context) ([]string, error)
}

var _ Source = (*DB)(nil)
