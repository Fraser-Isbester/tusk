package rules

import (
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
	EventSkipped  EventKind = "action skipped"
	EventClosed   EventKind = "violation closed"
	EventError    EventKind = "error"
)

// ViolationEvent is a timestamped entry in a violation's audit log.
type ViolationEvent struct {
	Time    time.Time
	Kind    EventKind
	Message string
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
	Active     bool
	DryRun     bool
	Events     []ViolationEvent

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

// ID returns the violation's id in its store, for ManualAction.
func (v Violation) ID() uint64 { return v.id }

// ViolationStore retains violations with TTL eviction and cooldown dedup.
type ViolationStore struct {
	mu         sync.Mutex
	violations []Violation
	lastAction map[violationKey]time.Time
	ttl        time.Duration
	maxSize    int
	nextID     uint64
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
	defer s.mu.Unlock()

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
					return existing.id, false
				}
			}
			s.lastAction[key] = time.Now()
			return existing.id, true
		}
	}

	// New violation
	s.nextID++
	v.id = s.nextID
	s.violations = append(s.violations, v)
	if len(s.violations) > s.maxSize {
		s.violations = s.violations[len(s.violations)-s.maxSize:]
	}
	// A new violation can reuse a key that is still cooling down (its predecessor
	// was closed by a transient gap); it must not re-fire the action.
	if last, ok := s.lastAction[key]; ok && cooldown > 0 && time.Since(last) < cooldown {
		return v.id, false
	}
	s.lastAction[key] = time.Now()
	return v.id, true
}

// AppendEvents appends events to the violation with the given id. It reports
// false when that violation is no longer stored (pruned or trimmed).
func (s *ViolationStore) AppendEvents(id uint64, events ...ViolationEvent) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			s.violations[i].Events = append(s.violations[i].Events, events...)
			return true
		}
	}
	return false
}

// AppendSkipOnce appends a skipped event unless the violation's latest event
// is already that same skip, so a session that stays blocked for many ticks is
// not logged on every one, while a block that returns after an action does.
func (s *ViolationStore) AppendSkipOnce(id uint64, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := len(s.violations) - 1; i >= 0; i-- {
		v := &s.violations[i]
		if v.id != id {
			continue
		}
		if last := v.LastEvent(); last.Kind == EventSkipped && last.Message == msg {
			return
		}
		v.Events = append(v.Events, ViolationEvent{Time: time.Now(), Kind: EventSkipped, Message: msg})
		return
	}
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

// get returns a copy of the violation with the given id.
func (s *ViolationStore) get(id uint64) (Violation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := len(s.violations) - 1; i >= 0; i-- {
		if s.violations[i].id == id {
			return snapshot(s.violations[i]), true
		}
	}
	return Violation{}, false
}

// snapshot copies v with its own Events, so a caller reading it never shares
// a backing array the store keeps appending to.
func snapshot(v Violation) Violation {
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
			result = append(result, snapshot(v))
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
	defer s.mu.Unlock()

	for i := range s.violations {
		v := &s.violations[i]
		set := live.forResource(v.ResourceType)
		if !v.Active || set == nil || set[v.Target.Key()] {
			continue
		}
		v.Active = false
		v.Events = append(v.Events, ViolationEvent{
			Time:    time.Now(),
			Kind:    EventClosed,
			Message: "target gone",
		})
	}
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
			result[v.Target.Backend.PID] = snapshot(v)
		}
	}
	return result
}
