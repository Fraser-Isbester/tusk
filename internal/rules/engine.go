package rules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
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
	database   db.Source
	violations *ViolationStore
	gate       ActionGate // immutable after NewEngine
	mu         sync.RWMutex
	// tickMu serializes Evaluate with Reload, so a tick runs wholly under one
	// rules+safety pair. Lock order: tickMu, then mu.
	tickMu sync.Mutex

	safety   Safety
	readOnly bool
	dir      Directory
	guards   *Guards
	window   actionWindow
	// attempts numbers action attempts, to rotate through violations whose
	// action does not end them.
	attempts atomic.Uint64
	now      func() time.Time

	actionTimeout time.Duration
}

// Option configures an Engine.
type Option func(*Engine, *engineSettings)

type engineSettings struct {
	ttl time.Duration
	max int
}

// WithRetention sets how long violations are kept and how many are retained.
// The default is 5 minutes and 1000 violations.
func WithRetention(ttl time.Duration, maxViolations int) Option {
	return func(_ *Engine, s *engineSettings) { s.ttl, s.max = ttl, maxViolations }
}

// WithSafety sets the blast-radius limits. Without it the engine uses
// DefaultSafety.
func WithSafety(s Safety) Option { return func(e *Engine, _ *engineSettings) { e.safety = s } }

// WithReadOnly makes the engine never send a gated action (cancel, terminate,
// anything but log): automatic actions stay dry-run annotations (BuildRules
// forces that), ManualAction refuses them, and log actions still run. Pair it with db.WithReadOnly, which
// enforces the same thing at the lowest layer.
func WithReadOnly() Option { return func(e *Engine, _ *engineSettings) { e.readOnly = true } }

// EngineOptions is what every binary passes to NewEngine for a profile: its
// safety limits, and WithReadOnly when the profile is read-only.
func EngineOptions(s Safety, readonly bool) []Option {
	opts := []Option{WithSafety(s)}
	if readonly {
		opts = append(opts, WithReadOnly())
	}
	return opts
}

// WithDirectory sets where role attributes and tusk's own backends come from.
// By default it is the engine's database, when there is one.
func WithDirectory(d Directory) Option { return func(e *Engine, _ *engineSettings) { e.dir = d } }

// WithClock replaces time.Now for the per-minute cap and the role cache.
func WithClock(now func() time.Time) Option {
	return func(e *Engine, _ *engineSettings) { e.now = now }
}

// NewEngine creates a new rules engine.
func NewEngine(rules []Rule, database db.Source, opts ...Option) *Engine {
	e := &Engine{
		rules:         rules,
		database:      database,
		safety:        DefaultSafety(),
		now:           time.Now,
		actionTimeout: actionTimeout,
	}
	if database != nil {
		e.dir = database
	}
	st := engineSettings{ttl: 5 * time.Minute, max: 1000}
	for _, o := range opts {
		o(e, &st)
	}
	e.violations = NewViolationStore(st.ttl, st.max)
	e.guards = newGuards(e.safety, e.dir, e.now, e.actionTimeout)
	return e
}

// ReadOnly reports whether the engine refuses to cancel or terminate.
func (e *Engine) ReadOnly() bool { return e.readOnly }

// Safety returns the engine's blast-radius limits.
func (e *Engine) Safety() Safety {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.safety
}

// Guards returns the engine's guards, so a caller that signals sessions on a
// person's behalf applies exactly the checks manual actions do.
func (e *Engine) Guards() *Guards { return e.guards }

// pendingAction is a gated action that passed the guards and waits for
// the per-tick and per-minute caps at the end of the tick.
type pendingAction struct {
	vid    uint64
	rule   *Rule
	target db.Target
}

// authorize asks the gate to permit the action of violation id. A nil error
// means go ahead. Otherwise the returned error is what to report, and a
// skipped event has been recorded (once per streak when automatic).
func (e *Engine) authorize(ctx context.Context, rule *Rule, id uint64, manual bool) error {
	if e.gate == nil || !Gated(rule.Action) {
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
	// Held for the whole tick: Reload waits for it, so the rules, the guards
	// and the caps of one tick always come from the same configuration.
	e.tickMu.Lock()
	defer e.tickMu.Unlock()
	e.mu.RLock()
	rules := e.rules
	e.mu.RUnlock()

	var pending []pendingAction
	needsRoles := false
	for i := range rules {
		if rules[i].Enabled && Gated(rules[i].Action) {
			needsRoles = true
		}
	}
	if needsRoles {
		e.guards.Refresh(ctx)
	}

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
						e.recordViolation(ctx, &pending, rule, db.QueryTarget(q.ID(), q.QueryStart), &qCopy, nil, nil)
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
						e.recordViolation(ctx, &pending, rule, db.TransactionTarget(t.ID(), t.XactStart), nil, &tCopy, nil)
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
						e.recordViolation(ctx, &pending, rule, db.BackendTarget(l.BlockedID()), nil, nil, &lCopy)
					}
				}
			}
		}
	}

	e.flush(ctx, pending)

	live := liveSet(snap)
	e.violations.MarkActive(live)
	e.violations.Prune()
}

func (e *Engine) recordViolation(ctx context.Context, pending *[]pendingAction, rule *Rule, target db.Target, qSnap *db.Query, tSnap *db.Transaction, lSnap *db.Lock) {
	now := time.Now()

	v := Violation{
		RuleName:        rule.Name,
		ResourceType:    rule.Resource,
		Target:          target,
		Expression:      rule.Expression,
		ActionName:      rule.Action.Name(),
		ActionGated:     Gated(rule.Action),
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

	var blocked *block
	if Gated(rule.Action) {
		blocked = e.guards.check(subjectOf(v))
	}
	if blocked != nil && !rule.DryRun {
		// Skipped without a "triggering" event: nothing is sent, and the
		// block is the whole story.
		e.violations.AppendSkipOnce(vid, blocked.skipMessage())
		// A block is not an attempt: once it clears, the action must be free to run.
		e.violations.ReleaseCooldown(vid)
		return
	}

	if rule.DryRun {
		e.appendActionEvents(vid, rule)
		if blocked != nil {
			e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventSkipped, Message: blocked.dryRunMessage()})
		}
		return
	}
	if Gated(rule.Action) {
		// Deferred to flush, which applies the caps. Its action and cooldown
		// events are written there, once the action is actually going out.
		*pending = append(*pending, pendingAction{vid: vid, rule: rule, target: target})
		return
	}

	e.appendActionEvents(vid, rule)
	// Execute outside the store lock: the action is a database round trip.
	e.execute(ctx, rule, target, vid, false)
}

func (e *Engine) appendActionEvents(vid uint64, rule *Rule) {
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
}

// flush executes the pending actions until a cap is reached, least recently
// attempted violation first (never attempted first, then oldest). Oldest-first
// alone would let violations whose action does not end them, such as a cancel
// of an idle-in-transaction session, take the whole budget every tick. A
// suppressed action releases its cooldown so it is retried on a later tick, and
// gets a skipped event; one warning covers the whole tick.
func (e *Engine) flush(ctx context.Context, pending []pendingAction) {
	if len(pending) == 0 {
		return
	}
	type order struct {
		attempt uint64
		created time.Time
	}
	ord := make(map[uint64]order, len(pending))
	for _, p := range pending {
		if attempt, created, ok := e.violations.flushOrder(p.vid); ok {
			ord[p.vid] = order{attempt, created}
		}
	}
	sort.SliceStable(pending, func(i, j int) bool {
		a, b := ord[pending[i].vid], ord[pending[j].vid]
		if a.attempt != b.attempt {
			return a.attempt < b.attempt
		}
		if !a.created.Equal(b.created) {
			return a.created.Before(b.created)
		}
		return pending[i].vid < pending[j].vid
	})

	now := e.now()
	sent := 0
	inWindow := e.window.count(now)
	var overTick, overMinute int
	for _, p := range pending {
		if ctx.Err() != nil {
			// Shutting down: nothing further starts, and the cooldown stays free.
			e.violations.ReleaseCooldown(p.vid)
			e.skip(p.vid, "action skipped: shutting down")
			continue
		}
		var g *block
		switch {
		case e.safety.MaxActionsPerTick > 0 && sent >= e.safety.MaxActionsPerTick:
			g = &block{guardMaxPerTick, fmt.Sprintf("limit of %d actions per tick reached; will retry on a later tick", e.safety.MaxActionsPerTick)}
			overTick++
		case e.safety.MaxActionsPerMinute > 0 && inWindow >= e.safety.MaxActionsPerMinute:
			g = &block{guardMaxPerMinute, fmt.Sprintf("limit of %d actions per minute reached; will retry on a later tick", e.safety.MaxActionsPerMinute)}
			overMinute++
		}
		if g != nil {
			e.violations.ReleaseCooldown(p.vid)
			e.violations.AppendSkipOnce(p.vid, g.skipMessage())
			continue
		}
		// The gate (e.g. --audit-required) has the last word before a signal
		// goes out. A refusal is not an attempt: the cooldown is given back.
		if err := e.authorize(ctx, p.rule, p.vid, false); err != nil {
			e.violations.ReleaseCooldown(p.vid)
			continue
		}
		e.appendActionEvents(p.vid, p.rule)
		e.violations.MarkAttempted(p.vid, e.attempts.Add(1))
		if _, signaled := e.run(ctx, p.rule, p.target, p.vid, false); signaled {
			sent++
			inWindow++
			e.window.add(now)
		}
	}
	if overTick+overMinute > 0 {
		slog.Warn("rules: action cap suppressed actions; they will be retried on later ticks",
			"suppressed_by_max_actions_per_tick", overTick,
			"suppressed_by_max_actions_per_minute", overMinute,
			"max_actions_per_tick", e.safety.MaxActionsPerTick,
			"max_actions_per_minute", e.safety.MaxActionsPerMinute)
	}
}

// execute runs the rule's action against the target and appends the outcome
// to the violation's log. It returns the message for display.
func (e *Engine) execute(ctx context.Context, rule *Rule, target db.Target, vid uint64, manual bool) string {
	msg, _ := e.run(ctx, rule, target, vid, manual)
	return msg
}

// run is execute that also reports whether the action counts against the
// caps: false when nothing was signaled because the target was gone, could not
// be verified, or a guard refused it at signal time.
func (e *Engine) run(ctx context.Context, rule *Rule, target db.Target, vid uint64, manual bool) (string, bool) {
	pid := target.Backend.PID
	if Gated(rule.Action) && e.readOnly {
		// Automatic actions are dry-run in a read-only profile and never get
		// here; this and db.ErrReadOnly are the backstops.
		b := readOnlyBlock()
		e.violations.AppendSkipOnce(vid, b.skipMessage())
		return b.skipMessage(), false
	}
	if Gated(rule.Action) {
		// The same checks again, atomically with the signal: the role cache
		// can be a minute stale.
		target.Guard = e.guards.SignalGuard()
		// The app name the guards were checked with must still be the
		// session's when the signal lands. Without a snapshot there is
		// nothing to compare.
		if v, ok := e.violations.get(vid); ok && (v.QuerySnap != nil || v.TransactionSnap != nil || v.LockSnap != nil) {
			app := subjectOf(v).App
			target.Guard.ExpectApp = &app
		}
	}
	// Detached from the caller's cancellation: a shutdown arriving after the
	// signal was sent must not turn a successful kill into a recorded failure,
	// or abort one in flight. The timeout still bounds how long it can take.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.actionTimeout)
	defer cancel()
	err := rule.Action.Execute(ctx, e.database, target)
	var guarded *db.GuardedError
	switch {
	case errors.Is(err, db.ErrReadOnly):
		b := readOnlyBlock()
		e.violations.AppendSkipOnce(vid, b.skipMessage())
		return b.skipMessage(), false
	case errors.As(err, &guarded):
		b := guardedBlock(guarded)
		e.violations.AppendSkipOnce(vid, b.skipMessage())
		e.violations.ReleaseCooldown(vid)
		return b.skipMessage(), false
	case errors.Is(err, db.ErrBackendGone):
		return e.skip(vid, fmt.Sprintf("action skipped: target on PID %d is gone or was reused by another backend, transaction or query", pid)), false
	case errors.Is(err, db.ErrIdentityUnknown):
		return e.skip(vid, unknownIdentity(target)), false
	case db.IsInsufficientPrivilege(err):
		msg := fmt.Sprintf("action failed: insufficient privilege to signal PID %d (the monitoring role needs pg_signal_backend or membership in the session's role): %s", pid, err.Error())
		e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventError, Manual: manual, Message: msg})
		return msg, true
	case err != nil:
		msg := fmt.Sprintf("action failed: %s", err.Error())
		e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventError, Manual: manual, Message: msg})
		return msg, true
	}
	msg := fmt.Sprintf("executed %s on PID %d", rule.Action.Name(), pid)
	e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventSent, Manual: manual, Message: msg})
	return msg, true
}

// unknownIdentity says why a target could not be verified. A visible session
// with no transaction or query start (a background worker, or a session that
// has not run one) has nothing to pin to, and no grant would change that.
func unknownIdentity(t db.Target) string {
	pid := t.Backend.PID
	if t.Scope != db.ScopeBackend && !t.Backend.BackendStart.IsZero() && t.Backend.BackendStart.Unix() != 0 {
		return fmt.Sprintf("action skipped: PID %d has no %s start recorded (a background worker, or a session that has not run one), so there is no %s to signal", pid, t.Scope, t.Scope)
	}

	return fmt.Sprintf("action skipped: cannot verify the identity of PID %d (its start times are hidden from the monitoring role; grant it pg_read_all_stats or pg_monitor)", pid)
}

// NoteSkipped records in the violation's log that a manual action on it was
// refused before it reached the engine (for instance by the UI's guard check),
// as the engine's own refusals of manual actions are.
func (e *Engine) NoteSkipped(id uint64, msg string) { e.manualSkip(id, msg) }

func (e *Engine) skip(vid uint64, msg string) string {
	e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventSkipped, Message: msg})
	return msg
}

// manualSkip is skip for a manual attempt: the event is marked Manual, so its
// audit record keeps the attempt's origin (and is not reported as a dry run)
// even when nothing else was recorded for it.
func (e *Engine) manualSkip(vid uint64, msg string) string {
	e.violations.AppendEvents(vid, ViolationEvent{Time: time.Now(), Kind: EventSkipped, Manual: true, Message: msg})
	return msg
}

// ManualAction fires the action of the violation with the given id (as shown
// to the user, see Violation.ID) and appends events to its log. The signal is
// verified against the violation's own target, so an exited backend, a reused
// PID, or a newer transaction or query is never signaled. It refuses if the
// rule was removed or its action changed since the violation was recorded.
// Returns the result message for display.
func (e *Engine) ManualAction(id uint64) string { return e.manualAction(id, nil) }

// ManualActionExpecting is ManualAction for a caller that showed the target to
// a person first (a confirmation): it refuses, sending nothing, unless the
// violation's action and target are still exactly the ones that were shown.
func (e *Engine) ManualActionExpecting(id uint64, action string, target db.Target) string {
	return e.manualAction(id, &expectation{action: action, target: target})
}

type expectation struct {
	action string
	target db.Target
}

func (e *Engine) manualAction(id uint64, want *expectation) string {
	v, ok := e.violations.get(id)
	if !ok {
		return "violation not found"
	}
	if want != nil && (v.ActionName != want.action || v.Target.Key() != want.target.Key()) {
		return e.manualSkip(id, "manual action skipped: the violation changed since it was shown")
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

	// First, before anything is recorded as triggered: a read-only profile
	// never sends a gated action, whatever the rule says.
	if rule != nil && e.readOnly && Gated(rule.Action) {
		return e.manualSkip(id, readOnlyBlock().skipMessage())
	}
	if rule == nil {
		return e.manualSkip(id, fmt.Sprintf("manual action skipped: rule %q no longer exists", v.RuleName))
	}
	if !v.Active {
		return e.manualSkip(id, "manual action skipped: violation closed; target no longer matches")
	}
	if rule.Action.Name() != v.ActionName {
		return e.manualSkip(id, fmt.Sprintf("manual action skipped: rule %q now runs %q, but this violation recorded %q",
			v.RuleName, rule.Action.Name(), v.ActionName))
	}
	// Same name, different kind of executor: the caller decided whether to
	// confirm from ActionGated, so a swap from a log action to a gated one
	// must not run unconfirmed.
	if Gated(rule.Action) != v.ActionGated {
		return e.manualSkip(id, fmt.Sprintf("manual action skipped: rule %q's %q action changed since this violation was recorded",
			v.RuleName, v.ActionName))
	}

	// Not subject to the caps (a person is deciding), but never past the
	// guards: a protected session needs an explicit confirmation that does not
	// exist yet, so it is refused. As on the automatic path, the guards come
	// before the gate and before anything is recorded as triggered, so a
	// refused session never reaches the audit log and the refusal names the
	// guard, not a gate failure.
	if Gated(rule.Action) {
		e.guards.Refresh(context.Background())
		if b := e.guards.check(subjectOf(v)); b != nil {
			return e.manualSkip(id, b.skipMessage())
		}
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

// Violation returns a copy of the violation with the given id (see
// Violation.ID), as ManualAction would see it.
func (e *Engine) Violation(id uint64) (Violation, bool) { return e.violations.lookup(id) }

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

// Reload replaces the rules and the safety limits as one unit. It waits for an
// evaluation in progress, and that tick completes under the old rules and
// limits, so no tick sees new rules with old limits or the reverse. The
// per-minute action history and the role cache are kept: actions already taken
// still count against the new limit, and a reload never resets the budget.
//
// A tick can be slow (every action is a database round trip and an audit
// gate may fsync), so the wait is unbounded; use ReloadNotifying to learn that
// it is happening.
//
// ManualAction is not serialized with Reload: its guard check and its signal
// guard each read the limits, so one manual action could straddle a swap. Only
// tuskd calls Reload and it has no manual actions. If Reload is ever wired
// into the TUI, ManualAction must take tickMu (or read one limits snapshot).
func (e *Engine) Reload(rules []Rule, safety Safety) {
	e.ReloadNotifying(rules, safety, nil)
}

// ReloadNotifying is Reload that calls onWait (when not nil) once, before it
// blocks, if an evaluation is in progress. It returns after the swap.
func (e *Engine) ReloadNotifying(rules []Rule, safety Safety, onWait func()) {
	if !e.tickMu.TryLock() {
		if onWait != nil {
			onWait()
		}
		e.tickMu.Lock()
	}
	defer e.tickMu.Unlock()
	e.mu.Lock()
	e.rules = rules
	e.safety = safety
	e.guards.setSafety(safety)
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
		"backend_type":    q.BackendType,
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
		"backend_type":   t.BackendType,
		"xact_duration":  t.XactDuration,
		"query_duration": t.QueryDuration,
		"query":          t.QueryText,
		"lock_count":     int64(t.LockCount),
	}
}

func lockActivation(l db.Lock) map[string]any {
	return map[string]any{
		"blocked_pid":           int64(l.BlockedPID),
		"blocking_pid":          int64(l.BlockingPID),
		"blocked_user":          l.BlockedUser,
		"blocking_user":         l.BlockingUser,
		"blocked_app":           l.BlockedApp,
		"blocking_app":          l.BlockingApp,
		"blocked_backend_type":  l.BlockedBackendType,
		"blocking_backend_type": l.BlockingBackendType,
		"lock_type":             l.LockType,
		"mode":                  l.Mode,
		"wait_duration":         l.WaitDuration,
	}
}
