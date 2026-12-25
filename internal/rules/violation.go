package rules

import (
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/db"
)

// EventKind identifies a type of violation lifecycle event.
type EventKind string

const (
	EventDetected EventKind = "violation detected"
	EventAction   EventKind = "action triggered"
	EventSent     EventKind = "action sent"
	EventCooldown EventKind = "cooldown set"
	EventClosed   EventKind = "violation closed"
	EventError    EventKind = "error"
	// EventSkipped records an action that was not sent: the ActionGate refused
	// it, its target was gone or could not be verified, or tuskd was shutting
	// down. It is emitted to the EventSink like any other event.
	EventSkipped EventKind = "action skipped"
	// EventIntent is the event an ActionGate is asked to authorize. It is
	// handed to the gate only; the store never appends it to a violation's
	// log or emits it to the EventSink, so a gate that records it (the audit
	// sink does) is its only writer.
	EventIntent EventKind = "action intent"
)

// ViolationEvent is a timestamped entry in a violation's audit log.
type ViolationEvent struct {
	Time    time.Time
	Kind    EventKind
	Message string
	// Seq is assigned by the store under its lock when the event is appended;
	// it increases monotonically across all violations of one store.
	Seq uint64
	// Manual marks events produced by ManualAction rather than the engine.
	Manual bool
}

// EventSink receives every violation event as it is appended. Implementations
// must not block the evaluation loop for long and must be safe for concurrent
// use. v is a copy that is safe to read without any store lock; its Events
// field is nil (the emitted event is e), which keeps emission O(1) for
// long-lived violations.
//
// Delivery happens after the store lock is released, so events appended from
// different goroutines (the daemon loop and ManualAction) may reach the sink
// out of order. e.Seq is the authoritative order; v.ID() correlates the events
// of one violation.
type EventSink interface {
	ViolationEvent(v Violation, e ViolationEvent)
}

// emission is an event queued for the sink while the store lock is held and
// delivered after it is released, so a slow sink never stalls the store.
type emission struct {
	v Violation
	e ViolationEvent
}

// Violation records that a rule fired against a resource, with a full
// lifecycle audit log of events.
type Violation struct {
	RuleName     string
	ResourceType ResourceType
	// Target is what the violation is about: the backend and, for transaction
	// and query rules, the transaction or query. For lock rules it is the
	// blocked backend. PIDs are reused and a pooled backend runs many
	// transactions and queries, so identity includes the starts.
	Target     db.Target
	Expression string
	ActionName string
	// ActionGated is Gated for the action recorded in ActionName: whether
	// firing it is enforcement (confirmed, guarded and refused when read-only)
	// rather than a log entry.
	ActionGated bool
	Active      bool
	DryRun      bool
	Events      []ViolationEvent

	QuerySnap       *db.Query
	TransactionSnap *db.Transaction
	LockSnap        *db.Lock

	// id identifies the violation inside its store. Callers append events by id
	// rather than through a pointer into the store's slice, which Prune and the
	// maxSize trim move out from under them.
	id uint64
	// attempt orders attempts across violations: 0 until the engine first
	// tried the violation's action, then the engine's attempt counter.
	attempt uint64
}

// ID identifies the violation within its store (unique per process run); pass
// it to ManualAction.
func (v Violation) ID() uint64 { return v.id }

// LastEvent returns the most recent event, or a zero event if empty.
func (v Violation) LastEvent() ViolationEvent {
	if len(v.Events) == 0 {
		return ViolationEvent{}
	}
	return v.Events[len(v.Events)-1]
}

// CreatedAt returns the timestamp of the first event.
func (v Violation) CreatedAt() time.Time {
	if len(v.Events) == 0 {
		return time.Time{}
	}
	return v.Events[0].Time
}

type violationKey struct {
	RuleName string
	Target   db.TargetKey
}

func (v *Violation) key() violationKey {
	return violationKey{RuleName: v.RuleName, Target: v.Target.Key()}
}

// ViolationStore retains violations with TTL eviction and cooldown dedup.
type ViolationStore struct {
	mu         sync.Mutex
	violations []Violation
	lastAction map[violationKey]time.Time
	ttl        time.Duration
	maxSize    int
	nextID     uint64
	seq        uint64
	sink       EventSink
	lastWarn   time.Time // last cap-eviction warning, rate-limits slog
}

// SetEventSink installs the sink that receives every appended event. nil
// disables emission. A swap is not a barrier: emissions already queued by
// concurrent appenders go to the sink that was installed when they were
// appended, and a sink installed late receives no backfill of earlier events.
func (s *ViolationStore) SetEventSink(sink EventSink) {
	s.mu.Lock()
	s.sink = sink
	s.mu.Unlock()
}

// emitAll delivers queued events; it must be called without s.mu held.
func (s *ViolationStore) emitAll(sink EventSink, pending []emission) {
	if sink == nil {
		return
	}
	for _, p := range pending {
		sink.ViolationEvent(p.v, p.e)
	}
}

// stamp assigns the next sequence number; s.mu must be held.
func (s *ViolationStore) stamp(e ViolationEvent) ViolationEvent {
	s.seq++
	e.Seq = s.seq
	return e
}

// forSink returns v without its event log; see EventSink.
func forSink(v Violation) Violation {
	v.Events = nil
	return v
}

// trimLocked enforces maxSize. Inactive violations go first, oldest first.
// If only active ones remain over the cap, the oldest active one is evicted
// with a closed event so its audit trail ends; its cooldown state is lost, so
// the same backend may be acted on again. The just-added violation (last) is
// never evicted. s.mu must be held.
func (s *ViolationStore) trimLocked() []emission {
	var pending []emission
	for len(s.violations) > s.maxSize {
		idx := slices.IndexFunc(s.violations[:len(s.violations)-1], func(v Violation) bool { return !v.Active })
		if idx < 0 {
			idx = 0
			v := &s.violations[0]
			v.Active = false
			e := s.stamp(ViolationEvent{Time: time.Now(), Kind: EventClosed, Message: "evicted: violation cap reached"})
			v.Events = append(v.Events, e)
			if s.sink != nil {
				pending = append(pending, emission{forSink(*v), e})
			}
			if time.Since(s.lastWarn) > time.Minute {
				s.lastWarn = time.Now()
				slog.Warn("violation cap reached: evicted an active violation; its cooldown state is lost",
					"rule", v.RuleName, "pid", v.Target.Backend.PID, "max_violations", s.maxSize)
			}
		}
		s.violations = slices.Delete(s.violations, idx, idx+1)
	}
	return pending
}

// NewViolationStore creates a new violation store.
func NewViolationStore(ttl time.Duration, maxSize int) *ViolationStore {
	return &ViolationStore{
		lastAction: make(map[violationKey]time.Time),
		ttl:        ttl,
		maxSize:    maxSize,
	}
}

// RecordOrUpdate finds an existing active violation for the same rule and
// resource identity (backend, plus transaction for transaction rules),
// or records v as a new one. It returns the violation's id, for AppendEvents,
// and whether the action should fire (not in cooldown).
func (s *ViolationStore) RecordOrUpdate(v Violation, cooldown time.Duration) (uint64, bool) {
	s.mu.Lock()
	id, act, pending := s.recordOrUpdateLocked(v, cooldown)
	sink := s.sink
	s.mu.Unlock()
	s.emitAll(sink, pending)
	return id, act
}

func (s *ViolationStore) recordOrUpdateLocked(v Violation, cooldown time.Duration) (uint64, bool, []emission) {

	key := v.key()

	for i := len(s.violations) - 1; i >= 0; i-- {
		existing := &s.violations[i]
		if existing.Active && existing.key() == key {
			// Update snapshot
			existing.QuerySnap = v.QuerySnap
			existing.TransactionSnap = v.TransactionSnap
			existing.LockSnap = v.LockSnap
			// Check cooldown
			if last, ok := s.lastAction[key]; ok && cooldown > 0 {
				if time.Since(last) < cooldown {
					return existing.id, false, nil
				}
			}
			s.lastAction[key] = time.Now()
			return existing.id, true, nil
		}
	}

	// New violation
	s.nextID++
	v.id = s.nextID
	// The initial events (detected) were never appended through AppendEvents.
	for i := range v.Events {
		v.Events[i] = s.stamp(v.Events[i])
	}
	s.violations = append(s.violations, v)
	var pending []emission
	if s.sink != nil {
		for _, e := range v.Events {
			pending = append(pending, emission{forSink(v), e})
		}
	}
	pending = append(pending, s.trimLocked()...)
	// A new violation can reuse a key that is still cooling down (its predecessor
	// was closed by a transient gap); it must not re-fire the action.
	if last, ok := s.lastAction[key]; ok && cooldown > 0 && time.Since(last) < cooldown {
		return v.id, false, pending
	}
	s.lastAction[key] = time.Now()
	return v.id, true, pending
}

// AppendEvents appends events to the violation with the given id. It reports
// false when that violation is no longer stored (pruned or trimmed).
func (s *ViolationStore) AppendEvents(id uint64, events ...ViolationEvent) bool {
	s.mu.Lock()
	var pending []emission
	found := false
	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			found = true
			for _, e := range events {
				e = s.stamp(e)
				s.violations[i].Events = append(s.violations[i].Events, e)
				if s.sink != nil {
					pending = append(pending, emission{forSink(s.violations[i]), e})
				}
			}
			break
		}
	}
	sink := s.sink
	s.mu.Unlock()
	s.emitAll(sink, pending)
	return found
}

// AppendSkipOnce appends a skipped event unless the violation's latest event
// is already that same skip, so a session that stays blocked for many ticks is
// not logged on every one, while a block that returns after an action does.
//
// The event goes through AppendEvents, so it is stamped and reaches the sink
// like any other. A concurrent append can at worst add a duplicate.
func (s *ViolationStore) AppendSkipOnce(id uint64, msg string) {
	s.mu.Lock()
	dup := false
	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			last := s.violations[i].LastEvent()
			dup = last.Kind == EventSkipped && last.Message == msg
			break
		}
	}
	s.mu.Unlock()
	if !dup {
		s.AppendEvents(id, ViolationEvent{Time: time.Now(), Kind: EventSkipped, Message: msg})
	}
}

// flushOrder returns what the engine orders pending actions by: the
// violation's last attempt and its creation time.
func (s *ViolationStore) flushOrder(id uint64) (attempt uint64, created time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			return s.violations[i].attempt, s.violations[i].CreatedAt(), true
		}
	}
	return 0, time.Time{}, false
}

// MarkAttempted records that the violation's action was tried as attempt seq.
func (s *ViolationStore) MarkAttempted(id, seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			s.violations[i].attempt = seq
			return
		}
	}
}

// ReleaseCooldown forgets that the violation's action fired, for an action
// that was deferred and so must stay eligible on the next tick.
func (s *ViolationStore) ReleaseCooldown(id uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			delete(s.lastAction, s.violations[i].key())
			return
		}
	}
}

// lookup returns a full copy (with its own Events) of the violation with the
// given id.
func (s *ViolationStore) lookup(id uint64) (Violation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			return copyViolation(s.violations[i]), true
		}
	}
	return Violation{}, false
}

// get returns a sink-style copy (no Events) of the violation with the given id.
func (s *ViolationStore) get(id uint64) (Violation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			return forSink(s.violations[i]), true
		}
	}
	return Violation{}, false
}

// newIntent stamps an EventIntent with the next sequence number without
// appending it anywhere, so the intent orders before the action's events.
func (s *ViolationStore) newIntent(manual bool, msg string) ViolationEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stamp(ViolationEvent{Time: time.Now(), Kind: EventIntent, Manual: manual, Message: msg})
}

// appendSkipped appends a skipped event unless the violation's latest event is
// already a skipped one, so a gate that stays closed adds one event per streak
// rather than one per tick. A concurrent manual trigger can at worst add a
// duplicate.
func (s *ViolationStore) appendSkipped(id uint64, e ViolationEvent) {
	s.mu.Lock()
	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			if n := len(s.violations[i].Events); n > 0 && s.violations[i].Events[n-1].Kind == EventSkipped {
				s.mu.Unlock()
				return
			}
			break
		}
	}
	s.mu.Unlock()
	s.AppendEvents(id, e)
}

// copyViolation copies v with its own Events, so a caller reading it never shares
// a backing array the store keeps appending to.
func copyViolation(v Violation) Violation {
	v.Events = slices.Clone(v.Events)
	return v
}

// Prune removes violations whose last event is older than TTL.
func (s *ViolationStore) Prune() {
	s.mu.Lock()
	defer s.mu.Unlock()

	cutoff := time.Now().Add(-s.ttl)
	n := 0
	for _, v := range s.violations {
		// Never prune active violations — they're still relevant
		if v.Active || v.LastEvent().Time.After(cutoff) || v.CreatedAt().After(cutoff) {
			s.violations[n] = v
			n++
		}
	}
	s.violations = s.violations[:n]

	for key, t := range s.lastAction {
		if t.Before(cutoff) {
			delete(s.lastAction, key)
		}
	}
}

// Recent returns violations within the TTL window, newest first.
func (s *ViolationStore) Recent() []Violation {
	s.mu.Lock()
	defer s.mu.Unlock()

	cutoff := time.Now().Add(-s.ttl)
	var result []Violation
	for i := len(s.violations) - 1; i >= 0; i-- {
		v := s.violations[i]
		if v.CreatedAt().After(cutoff) || v.LastEvent().Time.After(cutoff) {
			result = append(result, copyViolation(v))
		}
	}
	return result
}

// LiveSet is what is currently running, per resource type. A violation is
// live while the exact thing it was about is still in the snapshot of its own
// resource type: a transaction rule's (backend, xact_start) in Transactions, a
// query rule's (backend, query_start) in Queries, a lock rule's blocked
// backend in Locks. A nil map means that resource's fetch failed this tick, so
// nothing is known and its violations are left as they are; an empty non-nil
// map means nothing of that type is running.
type LiveSet struct {
	Queries      map[db.TargetKey]bool
	Transactions map[db.TargetKey]bool
	Locks        map[db.TargetKey]bool
}

func (l LiveSet) forResource(rt ResourceType) map[db.TargetKey]bool {
	switch rt {
	case ResourceQuery:
		return l.Queries
	case ResourceTransaction:
		return l.Transactions
	case ResourceLock:
		return l.Locks
	}
	return nil
}

// MarkActive closes active violations whose target is no longer live and
// appends a closed event. Closing is final: a closed violation is never
// reactivated, and a fresh match records a new violation instead.
func (s *ViolationStore) MarkActive(live LiveSet) {
	s.mu.Lock()
	var pending []emission

	for i := range s.violations {
		v := &s.violations[i]
		set := live.forResource(v.ResourceType)
		if !v.Active || set == nil || set[v.Target.Key()] {
			continue
		}
		v.Active = false
		e := s.stamp(ViolationEvent{
			Time:    time.Now(),
			Kind:    EventClosed,
			Message: "target gone",
		})
		v.Events = append(v.Events, e)
		if s.sink != nil {
			pending = append(pending, emission{forSink(*v), e})
		}
	}
	sink := s.sink
	s.mu.Unlock()
	s.emitAll(sink, pending)
}

// ViolatedPIDs returns a map of PIDs currently in active violation. It is for
// row highlighting only: code that acts on a violation must use its Backend.
func (s *ViolationStore) ViolatedPIDs() map[int]Violation {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make(map[int]Violation)
	for i := len(s.violations) - 1; i >= 0; i-- {
		v := s.violations[i]
		if !v.Active {
			continue
		}
		if _, exists := result[v.Target.Backend.PID]; !exists {
			result[v.Target.Backend.PID] = copyViolation(v)
		}
	}
	return result
}
