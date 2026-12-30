package rules

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Executor is the interface for rule actions. Implementations that signal a
// backend must verify the whole target (see client.CancelQueryByID).
type Executor interface {
	Execute(ctx context.Context, database client.Source, t client.Target) error
	Name() string
}

// TerminateAction calls pg_terminate_backend on the identified backend.
type TerminateAction struct{}

func (a *TerminateAction) Execute(ctx context.Context, database client.Source, t client.Target) error {
	return database.TerminateBackendByID(ctx, t)
}

func (a *TerminateAction) Name() string { return "terminate" }

// CancelAction calls pg_cancel_backend on the identified backend.
type CancelAction struct{}

func (a *CancelAction) Execute(ctx context.Context, database client.Source, t client.Target) error {
	return database.CancelQueryByID(ctx, t)
}

func (a *CancelAction) Name() string { return "cancel" }

// LogAction takes no database action. The engine's action and sent events
// already reach the EventSink, which is where the record of a "log" rule lives.
type LogAction struct{}

func (a *LogAction) Execute(_ context.Context, _ client.Source, _ client.Target) error {
	return nil
}

func (a *LogAction) Name() string { return "log" }
