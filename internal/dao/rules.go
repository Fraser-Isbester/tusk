package dao

import (
	"context"
	"sync"

	"github.com/fraser-isbester/tusk/internal/rules"
)

// engineRef is a rules engine that may not exist yet: a session without rules
// has none, and gets one when its first rule is added. The accessors over it
// are built before that and attached to the engine when it appears. It is
// locked because an accessor does not choose the goroutine it is read on.
type engineRef struct {
	mu     sync.Mutex
	engine *rules.Engine
}

// SetEngine attaches the engine, or replaces the one there was.
func (r *engineRef) SetEngine(e *rules.Engine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.engine = e
}

// Engine returns the engine, or nil while there is none.
func (r *engineRef) Engine() *rules.Engine {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.engine
}

// Rules reads the configured rules out of the rules engine. They are in
// memory already, so a read costs no round trip and can not fail.
type Rules struct{ engineRef }

// NewRules returns the accessor for the rules of engine, which may be nil.
func NewRules(engine *rules.Engine) *Rules {
	return &Rules{engineRef{engine: engine}}
}

// List returns the rules in the engine's order, which is the profile's.
// Without an engine there are none.
func (d *Rules) List(context.Context) ([]rules.Rule, error) {
	e := d.Engine()
	if e == nil {
		return nil, nil
	}
	return e.Rules(), nil
}
