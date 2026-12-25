package rules

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/db"
)

// Executor is the interface for rule actions. Implementations that signal a
// backend must verify the whole target (see db.CancelQueryByID).
type Executor interface {
	Execute(ctx context.Context, database db.Source, t db.Target) error
	Name() string
}

// BackendSignaler is implemented by an executor that signals a PostgreSQL
// backend (pg_cancel_backend, pg_terminate_backend), which on other users'
// sessions needs pg_signal_backend.
type BackendSignaler interface {
	SignalsBackend() bool
}

// SignalsBackend reports whether a signals a backend. It is separate from
// Gated: every action that signals is gated, but a gated action (a webhook,
// say) need not signal anything, so it is declared by the executor.
func SignalsBackend(a Executor) bool {
	s, ok := a.(BackendSignaler)
	return ok && s.SignalsBackend()
}

// TerminateAction calls pg_terminate_backend on the identified backend.
type TerminateAction struct{}

func (a *TerminateAction) Execute(ctx context.Context, database db.Source, t db.Target) error {
	return database.TerminateBackendByID(ctx, t)
}

func (a *TerminateAction) Name() string { return "terminate" }

func (a *TerminateAction) SignalsBackend() bool { return true }

// CancelAction calls pg_cancel_backend on the identified backend.
type CancelAction struct{}

func (a *CancelAction) Execute(ctx context.Context, database db.Source, t db.Target) error {
	return database.CancelQueryByID(ctx, t)
}

func (a *CancelAction) Name() string { return "cancel" }

func (a *CancelAction) SignalsBackend() bool { return true }

// LogAction takes no database action. The engine's action and sent events
// already reach the EventSink, which is where the record of a "log" rule lives.
type LogAction struct{}

func (a *LogAction) Execute(_ context.Context, _ db.Source, _ db.Target) error {
	return nil
}

func (a *LogAction) Name() string { return "log" }
