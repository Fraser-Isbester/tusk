package rules_test

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/client"
)

// cancelPID cancels pid's running query for test cleanup. It is raw SQL on
// purpose: the client package has no bare-PID signal method, so that production
// code cannot signal a PID that was reused.
func cancelPID(d *client.DB, pid int) {
	_, _ = d.Pool().Exec(context.Background(), "SELECT pg_cancel_backend($1)", pid)
}

// fakeDirectory is a rules.Directory backed by a fixed role list.
type fakeDirectory struct {
	roles []client.RoleAttr
	err   error
	own   map[int]bool
	calls int
}

func (d *fakeDirectory) RoleAttributes(context.Context) ([]client.RoleAttr, error) {
	d.calls++
	return d.roles, d.err
}

func (d *fakeDirectory) OwnBackend(pid int) bool { return d.own[pid] }
