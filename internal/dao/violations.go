package dao

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/rules"
)

// Violations reads the violation history out of the rules engine.
type Violations struct{ engineRef }

// NewViolations returns the accessor for the violations of engine, which may
// be nil.
func NewViolations(engine *rules.Engine) *Violations {
	return &Violations{engineRef{engine: engine}}
}

// List returns the violations the engine still remembers, newest first.
// Without an engine there are none.
func (d *Violations) List(context.Context) ([]rules.Violation, error) {
	e := d.Engine()
	if e == nil {
		return nil, nil
	}
	return e.RecentViolations(), nil
}
