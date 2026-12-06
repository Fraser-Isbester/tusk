package rules

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// actionTimeout bounds one action's database round trip. It matches the pool's
// statement_timeout.
const actionTimeout = 5 * time.Second

// Snapshot is the data fetched in one polling tick. It is an alias so the
// engine consumes the poller's snapshots directly. A resource whose fetch
// failed has a non-nil error and a nil slice: that is "unknown", not "empty",
// so its rules are not evaluated and its violations are not closed.
type Snapshot = snapshot.Snapshot

// Engine evaluates rules against snapshots and manages violation history.
type Engine struct {
	rules      []Rule
	database   *db.DB
	violations *ViolationStore
	gate       ActionGate // immutable after NewEngine
	mu         sync.RWMutex

	actionTimeout time.Duration
}

// NewEngine creates a new rules engine.
func NewEngine(rules []Rule, database *db.DB, violationTTL time.Duration, maxViolations int, opts ...Option) *Engine {
	e := &Engine{
		rules:      rules,
		database:   database,
		violations: NewViolationStore(violationTTL, maxViolations),

		actionTimeout: actionTimeout,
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
			if snap.QueriesErr != nil {
				continue
			}
			for _, q := range snap.Queries {
				activation := queryActivation(q)
				if matched, _, _ := rule.Program.Eval(activation); matched != nil {
					if b, ok := matched.Value().(bool); ok && b {
						qCopy := q
						e.recordViolation(ctx, rule, db.QueryTarget(q.ID(), q.QueryStart), &qCopy, nil, nil)
					}
				}
			}
		case ResourceTransaction:
			if snap.TransactionsErr != nil {
				continue
			}
			for _, t := range snap.Transactions {
				activation := transactionActivation(t)
				if matched, _, _ := rule.Program.Eval(activation); matched != nil {
					if b, ok := matched.Value().(bool); ok && b {
						tCopy := t
						e.recordViolation(ctx, rule, db.TransactionTarget(t.ID(), t.XactStart), nil, &tCopy, nil)
					}
				}
			}
		case ResourceLock:
			if snap.LocksErr != nil {
				continue
			}
			for _, l := range snap.Locks {
				activation := lockActivation(l)
				if matched, _, _ := rule.Program.Eval(activation); matched != nil {
					if b, ok := matched.Value().(bool); ok && b {
						lCopy := l
						e.recordViolation(ctx, rule, db.BackendTarget(l.BlockedID()), nil, nil, &lCopy)
					}
				}
			}
		}
	}

	live := liveSet(snap)
	e.violations.MarkActive(live)
	e.violations.Prune()
}

func (e *Engine) recordViolation(ctx context.Context, rule *Rule, target db.Target, qSnap *db.Query, tSnap *db.Transaction, lSnap *db.Lock) {
	now := time.Now()

	v := Violation{
		RuleName:        rule.Name,
		ResourceType:    rule.Resource,
		Target:          target,
		Expression:      rule.Expression,
		ActionName:      rule.Action.Name(),
		Active:          true,
		DryRun:          rule.DryRun,
		QuerySnap:       qSnap,
		TransactionSnap: tSnap,
		LockSnap:        lSnap,
		Events: []ViolationEvent{
			{Time: now, Kind: EventDetected, Message: fmt.Sprintf("PID %d matched rule %q", target.Backend.PID, rule.Name)},
		},
	}

	vid, shouldAct := e.violations.RecordOrUpdate(v, rule.Cooldown)

	if !shouldAct {
		// In cooldown — no action events to append
		return
	}
	if ctx.Err() != nil {
		// Shutting down: don't start an action. (One already in flight is
		// allowed to finish, see execute.)
		e.skip(vid, "action skipped: shutting down")
		return
	}

	// A dry run sends nothing, so only a real action needs authorization. On
	// refusal the cooldown RecordOrUpdate just consumed is given back, so the
	// next tick asks again instead of waiting out a cooldown for an action
	// that never happened.
	if !rule.DryRun {
		if err := e.authorize(ctx, rule, vid, false); err != nil {
			e.violations.releaseCooldown(v.key())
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
	e.violations.AppendEvents(vid, events...)

	if rule.DryRun {
		return
	}

	// Execute outside the store lock: the action is a database round trip.
	e.execute(ctx, rule, target, vid, false)
}

// execute runs the rule's action against the target and appends the outcome
// to the violation's log. It returns the message for display.
func (e *Engine) execute(ctx context.Context, rule *Rule, target db.Target, vid uint64, manual bool) string {
	pid := target.Backend.PID
	// Detached from the caller's cancellation: a shutdown arriving after the
	// signal was sent must not turn a successful kill into a recorded failure,
	// or abort one in flight. The timeout still bounds how long it can take.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.actionTimeout)
	defer cancel()
	err := rule.Action.Execute(ctx, e.database, target)
	switch {
	case errors.Is(err, db.ErrBackendGone):
		return e.skip(vid, fmt.Sprintf("action skipped: target on PID %d is gone or was reused by another backend, transaction or query", pid))
	case errors.Is(err, db.ErrIdentityUnknown):
		return e.skip(vid, fmt.Sprintf("action skipped: cannot verify the identity of PID %d (its start times are hidden from the monitoring role; grant it pg_read_all_stats or pg_monitor)", pid))
	case err != nil:
		msg := fmt.Sprintf("action failed: %s", err.Error())
		e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventError, Manual: manual, Message: msg})
		return msg
	}
	msg := fmt.Sprintf("executed %s on PID %d", rule.Action.Name(), pid)
	e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventSent, Manual: manual, Message: msg})
	return msg
}

func (e *Engine) skip(vid uint64, msg string) string {
	e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventSkipped, Message: msg})
	return msg
}

// ManualAction fires the action of the violation with the given id (as shown
// to the user, see Violation.ID) and appends events to its log. The signal is
// verified against the violation's own target, so an exited backend, a reused
// PID, or a newer transaction or query is never signaled. It refuses if the
// rule was removed or its action changed since the violation was recorded.
// Returns the result message for display.
func (e *Engine) ManualAction(id uint64) string {
	v, ok := e.violations.get(id)
	if !ok {
		return "violation not found"
	}

	e.mu.RLock()
	var rule *Rule
	for i := range e.rules {
		if e.rules[i].Name == v.RuleName {
			rule = &e.rules[i]
			break
		}
	}
	e.mu.RUnlock()

	if rule == nil {
		return e.skip(id, fmt.Sprintf("manual action skipped: rule %q no longer exists", v.RuleName))
	}
	if !v.Active {
		return e.skip(id, "manual action skipped: violation closed; target no longer matches")
	}
	if rule.Action.Name() != v.ActionName {
		return e.skip(id, fmt.Sprintf("manual action skipped: rule %q now runs %q, but this violation recorded %q",
			v.RuleName, rule.Action.Name(), v.ActionName))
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
	return e.execute(context.Background(), rule, v.Target, id, true)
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

// liveSet builds the per-resource liveness sets from a snapshot.
func liveSet(snap Snapshot) LiveSet {
	// A resource whose fetch failed keeps a nil map: its liveness is unknown.
	var live LiveSet
	if snap.QueriesErr == nil {
		live.Queries = make(map[db.TargetKey]bool, len(snap.Queries))
		for _, q := range snap.Queries {
			live.Queries[db.QueryTarget(q.ID(), q.QueryStart).Key()] = true
		}
	}
	if snap.TransactionsErr == nil {
		live.Transactions = make(map[db.TargetKey]bool, len(snap.Transactions))
		for _, t := range snap.Transactions {
			live.Transactions[db.TransactionTarget(t.ID(), t.XactStart).Key()] = true
		}
	}
	if snap.LocksErr == nil {
		live.Locks = make(map[db.TargetKey]bool, len(snap.Locks))
		for _, l := range snap.Locks {
			live.Locks[db.BackendTarget(l.BlockedID()).Key()] = true
		}
	}
	return live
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
