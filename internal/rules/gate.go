package rules

import "context"

// ActionGate is consulted before the engine sends a cancel or terminate,
// automatic or manual. It is separate from EventSink on purpose: a sink is
// fire-and-forget and cannot veto anything, while a gate's error stops the
// action.
//
// Authorize receives the violation (without its Events, like an EventSink) and
// an event of Kind EventIntent describing the action about to be sent: its Seq
// orders it before the action's own events and Manual marks a manual trigger.
// v.ActionName names the action. A nil return authorizes the action; any error
// blocks it. The engine records the refusal as an EventSkipped event, does not
// consume the rule's cooldown, and tries again on a later tick.
//
// The engine calls Authorize from the evaluation loop and from ManualAction,
// so implementations must be safe for concurrent use. They run synchronously
// before the action: a slow gate delays enforcement.
//
// Dry-run firings and "log" actions send nothing and are never gated.
type ActionGate interface {
	Authorize(ctx context.Context, v Violation, intent ViolationEvent) error
}

// Option configures an Engine.
type Option func(*Engine)

// WithActionGate installs the gate consulted before every gated action. A nil
// gate (the default) authorizes everything.
func WithActionGate(g ActionGate) Option {
	return func(e *Engine) { e.gate = g }
}

// gated reports whether sending a must pass the gate. Everything except the
// log action does, so an executor the engine does not know fails closed.
func gated(a Executor) bool {
	_, isLog := a.(*LogAction)
	return !isLog
}
