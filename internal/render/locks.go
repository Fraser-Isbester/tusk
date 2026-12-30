package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Locks renders blocked/blocking pairs.
type Locks struct{}

// Header returns the columns.
func (Locks) Header() model1.Header {
	return model1.Columns("BLOCKED", "BLOCKER", "TYPE", "MODE", "WAIT", "*BLOCKER APP")
}

// Render fills row for one pair.
func (Locks) Render(l client.Lock, row *model1.Row) bool {
	row.ID = lockKey{l.BlockedID().Key(), l.BlockingID().Key(), l.BlockingXactStart.UnixMicro(), l.LockType, l.Mode}
	row.Add(theme.ColorYellow,
		fmt.Sprintf("%d", l.BlockedPID),
		fmt.Sprintf("%d", l.BlockingPID),
		l.LockType,
		l.Mode,
		FormatDuration(l.WaitDuration),
		l.BlockingApp,
	)
	return true
}

// lockKey is the identity of a row: who waits on whom, for what.
type lockKey struct {
	blocked, blocking client.BackendKey
	xact              int64
	lockType, mode    string
}
