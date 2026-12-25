package rules

import "context"

// ActionGate is consulted before the engine sends a gated action (cancel,
// terminate or any executor other than log), automatic or manual. It is
// separate from EventSink on purpose: a sink is fire-and-forget and cannot veto
// anything, while a gate's error stops the action.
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

// WithActionGate installs the gate consulted before every gated action. A nil
// gate (the default) authorizes everything.
func WithActionGate(g ActionGate) Option {
	return func(e *Engine, _ *engineSettings) { e.gate = g }
}

// Gated is the one predicate that decides whether an action is enforcement:
// everything except the log action is. A gated action is deferred to flush,
// which applies the guards (client backend only, protected roles and apps), the
// per-tick and per-minute caps and then the gate; a read-only engine refuses it.
// There is no list of known signaling actions, so an executor the engine does
// not know fails closed, under the strictest treatment. Code outside the engine
// (the TUI's confirmation, tuskd's metrics) asks this rather than going by
// action name; see also Violation.ActionGated.
func Gated(a Executor) bool {
	_, isLog := a.(*LogAction)
	return !isLog
}
