package rules_test

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/db"
)

// fakeDirectory is a rules.Directory backed by a fixed role list.
type fakeDirectory struct {
	roles []db.RoleAttr
	err   error
	own   map[int]bool
	calls int
}

func (d *fakeDirectory) RoleAttributes(context.Context) ([]db.RoleAttr, error) {
	d.calls++
	return d.roles, d.err
}

func (d *fakeDirectory) OwnBackend(pid int) bool { return d.own[pid] }
