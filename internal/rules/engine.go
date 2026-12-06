package rules

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// Snapshot is the data fetched in one polling tick. It is an alias so the
// engine consumes the poller's snapshots directly. A resource whose fetch
// failed has a nil slice and is currently evaluated as empty.
type Snapshot = snapshot.Snapshot

// Engine evaluates rules against snapshots and manages violation history.
type Engine struct {
	rules      []Rule
	database   *db.DB
	violations *ViolationStore
	gate       ActionGate // immutable after NewEngine
	mu         sync.RWMutex
}

// NewEngine creates a new rules engine.
func NewEngine(rules []Rule, database *db.DB, violationTTL time.Duration, maxViolations int, opts ...Option) *Engine {
	e := &Engine{
		rules:      rules,
		database:   database,
		violations: NewViolationStore(violationTTL, maxViolations),
	}
	for _, o := range opts {
		o(e)
	}
	return e
}

// authorize asks the gate to permit the action of violation id. A nil error
// means go ahead. Otherwise the returned error is what to report, and a
// skipped event has been recorded (once per streak when automatic).
func (e *Engine) authorize(ctx context.Context, rule *Rule, id uint64, manual bool) error {
	if e.gate == nil || !gated(rule.Action) {
		return nil
	}
	v, ok := e.violations.get(id)
	if !ok {
		return fmt.Errorf("violation %d no longer tracked", id)
	}
	intent := e.violations.newIntent(manual, fmt.Sprintf("intent to %s", rule.Action.Name()))
	err := e.gate.Authorize(ctx, v, intent)
	if err == nil {
		return nil
	}
	skipped := ViolationEvent{
		Time:    time.Now(),
		Kind:    EventSkipped,
		Manual:  manual,
		Message: fmt.Sprintf("blocked by action gate: %s", err.Error()),
	}
	if manual {
		e.violations.AppendEvents(id, skipped)
	} else {
		e.violations.appendSkipped(id, skipped)
	}
	return err
}

// SetEventSink installs the sink that receives every violation event as it is
// appended. A nil sink (the default) disables emission. A swap is not a
// barrier and a late-installed sink gets no backfill; see ViolationStore.
func (e *Engine) SetEventSink(sink EventSink) {
	e.violations.SetEventSink(sink)
}

// Evaluate runs all rules against the snapshot.
func (e *Engine) Evaluate(ctx context.Context, snap Snapshot) {
	e.mu.RLock()
	rules := e.rules
	e.mu.RUnlock()

	for i := range rules {
		rule := &rules[i]
		if !rule.Enabled {
			continue
		}

		switch rule.Resource {
		case ResourceQuery:
			for _, q := range snap.Queries {
				activation := queryActivation(q)
				if matched, _, _ := rule.Program.Eval(activation); matched != nil {
					if b, ok := matched.Value().(bool); ok && b {
						qCopy := q
						e.recordViolation(ctx, rule, q.PID, &qCopy, nil, nil)
					}
				}
			}
		case ResourceTransaction:
			for _, t := range snap.Transactions {
				activation := transactionActivation(t)
				if matched, _, _ := rule.Program.Eval(activation); matched != nil {
					if b, ok := matched.Value().(bool); ok && b {
						tCopy := t
						e.recordViolation(ctx, rule, t.PID, nil, &tCopy, nil)
					}
				}
			}
		case ResourceLock:
			for _, l := range snap.Locks {
				activation := lockActivation(l)
				if matched, _, _ := rule.Program.Eval(activation); matched != nil {
					if b, ok := matched.Value().(bool); ok && b {
						lCopy := l
						e.recordViolation(ctx, rule, l.BlockedPID, nil, nil, &lCopy)
					}
				}
			}
		}
	}

	// Mark violations as active/closed based on current snapshot PIDs.
	activePIDs := make(map[int]bool, len(snap.Queries)+len(snap.Transactions)+len(snap.Locks))
	for _, q := range snap.Queries {
		activePIDs[q.PID] = true
	}
	for _, t := range snap.Transactions {
		activePIDs[t.PID] = true
	}
	for _, l := range snap.Locks {
		activePIDs[l.BlockedPID] = true
		activePIDs[l.BlockingPID] = true
	}
	e.violations.MarkActive(activePIDs)
	e.violations.Prune()
}

func (e *Engine) recordViolation(ctx context.Context, rule *Rule, pid int, qSnap *db.Query, tSnap *db.Transaction, lSnap *db.Lock) {
	now := time.Now()

	v := Violation{
		RuleName:        rule.Name,
		ResourceType:    rule.Resource,
		PID:             pid,
		Expression:      rule.Expression,
		ActionName:      rule.Action.Name(),
		Active:          true,
		DryRun:          rule.DryRun,
		QuerySnap:       qSnap,
		TransactionSnap: tSnap,
		LockSnap:        lSnap,
		Events: []ViolationEvent{
			{Time: now, Kind: EventDetected, Message: fmt.Sprintf("PID %d matched rule %q", pid, rule.Name)},
		},
	}

	id, shouldAct := e.violations.RecordOrUpdate(v, rule.Cooldown)

	if !shouldAct {
		// In cooldown — no action events to append
		return
	}

	// A dry run sends nothing, so only a real action needs authorization. On
	// refusal the cooldown RecordOrUpdate just consumed is given back, so the
	// next tick asks again instead of waiting out a cooldown for an action
	// that never happened.
	if !rule.DryRun {
		if err := e.authorize(ctx, rule, id, false); err != nil {
			e.violations.releaseCooldown(rule.Name, pid)
			return
		}
	}

	dryRunStr := ""
	if rule.DryRun {
		dryRunStr = " dry-run=true"
	}
	events := []ViolationEvent{{
		Time:    time.Now(),
		Kind:    EventAction,
		Message: fmt.Sprintf("triggering action `%s`%s", rule.Action.Name(), dryRunStr),
	}}
	if rule.Cooldown > 0 {
		events = append(events, ViolationEvent{
			Time:    time.Now(),
			Kind:    EventCooldown,
			Message: fmt.Sprintf("cooldown %s", rule.Cooldown),
		})
	}
	e.violations.AppendEvents(id, events...)

	if rule.DryRun {
		return
	}

	// Execute outside the store lock: the action is a database round trip.
	if err := rule.Action.Execute(ctx, e.database, pid); err != nil {
		e.violations.AppendEvents(id, ViolationEvent{
			Time:    time.Now(),
			Kind:    EventError,
			Message: fmt.Sprintf("action failed: %s", err.Error()),
		})
	} else {
		e.violations.AppendEvents(id, ViolationEvent{
			Time:    time.Now(),
			Kind:    EventSent,
			Message: fmt.Sprintf("executed %s on PID %d", rule.Action.Name(), pid),
		})
	}
}

// ManualAction manually fires an action for a violation and appends events to the log.
// Returns the result message for display.
func (e *Engine) ManualAction(ruleName string, pid int) string {
	e.mu.RLock()
	var rule *Rule
	for i := range e.rules {
		if e.rules[i].Name == ruleName {
			rule = &e.rules[i]
			break
		}
	}
	e.mu.RUnlock()

	if rule == nil {
		return fmt.Sprintf("rule %q not found", ruleName)
	}

	id, ok := e.violations.latestID(ruleName, pid)
	if !ok {
		return "violation not found"
	}

	if err := e.authorize(context.Background(), rule, id, true); err != nil {
		return fmt.Sprintf("action blocked: %s", err.Error())
	}

	e.violations.AppendEvents(id, ViolationEvent{
		Time:    time.Now(),
		Kind:    EventAction,
		Manual:  true,
		Message: fmt.Sprintf("manual trigger of `%s`", rule.Action.Name()),
	})

	err := rule.Action.Execute(context.Background(), e.database, pid)
	if err != nil {
		msg := fmt.Sprintf("action failed: %s", err.Error())
		e.violations.AppendEvents(id, ViolationEvent{
			Time:    time.Now(),
			Kind:    EventError,
			Manual:  true,
			Message: msg,
		})
		return msg
	}

	msg := fmt.Sprintf("executed %s on PID %d", rule.Action.Name(), pid)
	e.violations.AppendEvents(id, ViolationEvent{
		Time:    time.Now(),
		Kind:    EventSent,
		Manual:  true,
		Message: msg,
	})
	return msg
}

// RecentViolations returns violation history within TTL, newest first.
func (e *Engine) RecentViolations() []Violation {
	return e.violations.Recent()
}

// ViolatedPIDs returns a map of PIDs currently in active violation.
func (e *Engine) ViolatedPIDs() map[int]Violation {
	return e.violations.ViolatedPIDs()
}

// Rules returns a snapshot of the configured rules.
func (e *Engine) Rules() []Rule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	result := make([]Rule, len(e.rules))
	copy(result, e.rules)
	return result
}

// UpdateRules hot-swaps the rule set.
func (e *Engine) UpdateRules(rules []Rule) {
	e.mu.Lock()
	e.rules = rules
	e.mu.Unlock()
}

// RuleCount returns the number of active rules.
func (e *Engine) RuleCount() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	count := 0
	for _, r := range e.rules {
		if r.Enabled {
			count++
		}
	}
	return count
}

// --- Activation builders ---

func queryActivation(q db.Query) map[string]any {
	return map[string]any{
		"pid":             int64(q.PID),
		"user":            q.User,
		"app":             q.App,
		"database":        q.Database,
		"client_addr":     q.ClientAddr,
		"state":           q.State,
		"duration":        q.Duration,
		"wait_event_type": q.WaitEventType,
		"wait_event":      q.WaitEvent,
		"query":           q.QueryText,
		"route":           q.Comment.Route,
		"controller":      q.Comment.Controller,
		"action_name":     q.Comment.Action,
		"framework":       q.Comment.Framework,
		"blocked_by":      int64(q.BlockedBy),
		"query_id":        q.QueryID,
	}
}

func transactionActivation(t db.Transaction) map[string]any {
	return map[string]any{
		"pid":            int64(t.PID),
		"user":           t.User,
		"app":            t.App,
		"database":       t.Database,
		"state":          t.State,
		"xact_duration":  t.XactDuration,
		"query_duration": t.QueryDuration,
		"query":          t.QueryText,
		"lock_count":     int64(t.LockCount),
	}
}

func lockActivation(l db.Lock) map[string]any {
	return map[string]any{
		"blocked_pid":   int64(l.BlockedPID),
		"blocking_pid":  int64(l.BlockingPID),
		"blocked_user":  l.BlockedUser,
		"blocking_user": l.BlockingUser,
		"blocked_app":   l.BlockedApp,
		"blocking_app":  l.BlockingApp,
		"lock_type":     l.LockType,
		"mode":          l.Mode,
		"wait_duration": l.WaitDuration,
	}
}
