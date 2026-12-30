// Package clienttest provides an in-memory client.Source for specs. It returns what
// its fields say and records the actions taken on it; it never touches a
// network.
package clienttest

import (
	"context"
	"sync"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Fake is a client.Source whose answers are plain fields. The zero value answers
// every read with an empty result. Set the fields before the Fake is shared;
// only the recorded calls are safe to read concurrently.
type Fake struct {
	Name string // which "database" this is, for specs that tell two apart

	Queries      []client.Query
	Transactions []client.Transaction
	Locks        []client.Lock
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

var _ client.Source = (*Fake)(nil)

func (f *Fake) GetActiveQueries(context.Context) ([]client.Query, error) { return f.Queries, f.Err }
func (f *Fake) GetTransactions(context.Context) ([]client.Transaction, error) {
	return f.Transactions, f.Err
}
func (f *Fake) GetLocks(context.Context) ([]client.Lock, error) { return f.Locks, f.Err }

func (f *Fake) GetServerInfo(context.Context) (*client.ServerInfo, error) {
	return &client.ServerInfo{Version: "PostgreSQL fake"}, f.Err
}
func (f *Fake) GetDatabaseStats(context.Context) (*client.DatabaseStats, error) {
	return &client.DatabaseStats{}, f.Err
}
func (f *Fake) GetConnections(context.Context) ([]client.ConnectionGroup, error) { return nil, f.Err }
func (f *Fake) GetTables(context.Context) ([]client.TableInfo, error)            { return nil, f.Err }
func (f *Fake) GetTableDetail(context.Context, string, string) (*client.TableDetail, error) {
	return &client.TableDetail{}, f.Err
}
func (f *Fake) GetIndexes(context.Context) ([]client.IndexInfo, error)      { return nil, f.Err }
func (f *Fake) GetDatabases(context.Context) ([]client.DatabaseInfo, error) { return nil, f.Err }
func (f *Fake) GetRoles(context.Context) ([]client.RoleInfo, error)         { return nil, f.Err }
func (f *Fake) GetSlowQueries(context.Context) ([]client.SlowQuery, error)  { return nil, f.Err }
func (f *Fake) GetReplication(context.Context) (*client.ReplicationStatus, error) {
	return &client.ReplicationStatus{}, f.Err
}
func (f *Fake) GetReplicationSlots(context.Context) ([]client.ReplicationSlot, error) {
	return nil, f.Err
}
func (f *Fake) GetMaintenance(context.Context) (*client.MaintenanceStatus, error) {
	return &client.MaintenanceStatus{}, f.Err
}

// ExplainPrivileged reports an unprivileged role, so planning never asks.
func (f *Fake) ExplainPrivileged(context.Context) (bool, error) { return false, f.Err }

func (f *Fake) Explain(context.Context, client.ExplainRequest) (*client.ExplainResult, error) {
	return &client.ExplainResult{}, f.Err
}

func (f *Fake) ListDatabases(context.Context) ([]string, error) { return f.Databases, f.Err }

// ReadOnly is the ReadOnlySource field.
func (f *Fake) ReadOnly() bool { return f.ReadOnlySource }

// RoleAttributes reports no roles.
func (f *Fake) RoleAttributes(context.Context) ([]client.RoleAttr, error) { return nil, f.Err }

// OwnBackend reports that no backend is tusk's own.
func (f *Fake) OwnBackend(int) bool { return false }

// Capabilities reports a fully privileged role, so no capability notice
// appears over what a spec is looking at.
func (f *Fake) Capabilities(context.Context) (client.Capabilities, error) {
	return client.Capabilities{
		User: "tester", ReadAllStats: true, SignalBackend: true,
		StatStatements: client.StatStatementsOK,
	}, f.Err
}

// CancelQueryByID records the target's pid.
func (f *Fake) CancelQueryByID(_ context.Context, t client.Target) error {
	if f.ReadOnlySource {
		return client.ErrReadOnly
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, t.Backend.PID)
	return f.Err
}

// TerminateBackendByID records the target's pid.
func (f *Fake) TerminateBackendByID(_ context.Context, t client.Target) error {
	if f.ReadOnlySource {
		return client.ErrReadOnly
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
