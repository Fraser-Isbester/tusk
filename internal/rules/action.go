package rules

import (
	"context"
	"log"

	"github.com/fraser-isbester/tusk/internal/db"
)

// Executor is the interface for rule actions. Implementations that signal a
// backend must verify id.BackendStart and return db.ErrBackendGone on mismatch.
type Executor interface {
	Execute(ctx context.Context, database *db.DB, id db.BackendID) error
	Name() string
}

// TerminateAction calls pg_terminate_backend on the identified backend.
type TerminateAction struct{}

func (a *TerminateAction) Execute(ctx context.Context, database *db.DB, id db.BackendID) error {
	return database.TerminateBackendByID(ctx, id)
}

func (a *TerminateAction) Name() string { return "terminate" }

// CancelAction calls pg_cancel_backend on the identified backend.
type CancelAction struct{}

func (a *CancelAction) Execute(ctx context.Context, database *db.DB, id db.BackendID) error {
	return database.CancelQueryByID(ctx, id)
}

func (a *CancelAction) Name() string { return "cancel" }

// LogAction writes a log line to stderr.
type LogAction struct{}

func (a *LogAction) Execute(_ context.Context, _ *db.DB, id db.BackendID) error {
	log.Printf("[rules] violation on PID %d", id.PID)
	return nil
}

func (a *LogAction) Name() string { return "log" }
