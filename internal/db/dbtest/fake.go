// Package dbtest provides an in-memory db.Source for specs. It returns what
// its fields say and records the actions taken on it; it never touches a
// network.
package dbtest

import (
	"context"
	"sync"

	"github.com/fraser-isbester/tusk/internal/db"
)

// Fake is a db.Source whose answers are plain fields. The zero value answers
// every read with an empty result. Set the fields before the Fake is shared;
// only the recorded calls are safe to read concurrently.
type Fake struct {
	Name string // which "database" this is, for specs that tell two apart

	Queries      []db.Query
	Transactions []db.Transaction
	Locks        []db.Lock
	Databases    []string

	// Err, when set, fails every read.
	Err error
	// ReadOnlySource makes the Fake refuse to signal, as a readonly profile's
	// DB does.
	ReadOnlySource bool

	mu         sync.Mutex
	canceled   []int
	terminated []int
	closed     bool
}

var _ db.Source = (*Fake)(nil)

func (f *Fake) GetActiveQueries(context.Context) ([]db.Query, error) { return f.Queries, f.Err }
func (f *Fake) GetTransactions(context.Context) ([]db.Transaction, error) {
	return f.Transactions, f.Err
}
func (f *Fake) GetLocks(context.Context) ([]db.Lock, error) { return f.Locks, f.Err }

func (f *Fake) GetServerInfo(context.Context) (*db.ServerInfo, error) {
	return &db.ServerInfo{Version: "PostgreSQL fake"}, f.Err
}
func (f *Fake) GetDatabaseStats(context.Context) (*db.DatabaseStats, error) {
	return &db.DatabaseStats{}, f.Err
}
func (f *Fake) GetConnections(context.Context) ([]db.ConnectionGroup, error) { return nil, f.Err }
func (f *Fake) GetTables(context.Context) ([]db.TableInfo, error)            { return nil, f.Err }
func (f *Fake) GetTableDetail(context.Context, string, string) (*db.TableDetail, error) {
	return &db.TableDetail{}, f.Err
}
func (f *Fake) GetIndexes(context.Context) ([]db.IndexInfo, error)      { return nil, f.Err }
func (f *Fake) GetDatabases(context.Context) ([]db.DatabaseInfo, error) { return nil, f.Err }
func (f *Fake) GetRoles(context.Context) ([]db.RoleInfo, error)         { return nil, f.Err }
func (f *Fake) GetSlowQueries(context.Context) ([]db.SlowQuery, error)  { return nil, f.Err }
func (f *Fake) GetReplication(context.Context) (*db.ReplicationStatus, error) {
	return &db.ReplicationStatus{}, f.Err
}
func (f *Fake) GetReplicationSlots(context.Context) ([]db.ReplicationSlot, error) {
	return nil, f.Err
}
func (f *Fake) GetMaintenance(context.Context) (*db.MaintenanceStatus, error) {
	return &db.MaintenanceStatus{}, f.Err
}

// ExplainPrivileged reports an unprivileged role, so planning never asks.
func (f *Fake) ExplainPrivileged(context.Context) (bool, error) { return false, f.Err }

func (f *Fake) Explain(context.Context, db.ExplainRequest) (*db.ExplainResult, error) {
	return &db.ExplainResult{}, f.Err
}

func (f *Fake) ListDatabases(context.Context) ([]string, error) { return f.Databases, f.Err }

// ReadOnly is the ReadOnlySource field.
func (f *Fake) ReadOnly() bool { return f.ReadOnlySource }

// RoleAttributes reports no roles.
func (f *Fake) RoleAttributes(context.Context) ([]db.RoleAttr, error) { return nil, f.Err }

// OwnBackend reports that no backend is tusk's own.
func (f *Fake) OwnBackend(int) bool { return false }

// Capabilities reports a fully privileged role, so no capability notice
// appears over what a spec is looking at.
func (f *Fake) Capabilities(context.Context) (db.Capabilities, error) {
	return db.Capabilities{
		User: "tester", ReadAllStats: true, SignalBackend: true,
		StatStatements: db.StatStatementsOK,
	}, f.Err
}

// CancelQueryByID records the target's pid.
func (f *Fake) CancelQueryByID(_ context.Context, t db.Target) error {
	if f.ReadOnlySource {
		return db.ErrReadOnly
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, t.Backend.PID)
	return f.Err
}

// TerminateBackendByID records the target's pid.
func (f *Fake) TerminateBackendByID(_ context.Context, t db.Target) error {
	if f.ReadOnlySource {
		return db.ErrReadOnly
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terminated = append(f.terminated, t.Backend.PID)
	return f.Err
}

// StoppedQueries returns the pids passed to CancelQueryByID. (Named so the
// signal-guard spec does not take a read-only accessor for a signaler.)
func (f *Fake) StoppedQueries() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.canceled...)
}

// EndedBackends returns the pids passed to TerminateBackendByID.
func (f *Fake) EndedBackends() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.terminated...)
}

// Close marks the fake closed; it is what a session's CloseDB would call.
func (f *Fake) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

// Closed reports whether Close ran.
func (f *Fake) Closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}
