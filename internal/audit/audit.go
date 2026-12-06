// Package audit persists rules.Violation events as JSON lines. It lives apart
// from internal/rules so the engine stays free of I/O and encoding concerns.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/fraser-isbester/tusk/internal/rules"
)

// MaxQueryRunes bounds the query text written to one audit line.
const MaxQueryRunes = 1024

// Record is one audit line. Field names are a stable, documented contract;
// other sinks (webhook notifications) embed it to share that contract.
type Record struct {
	Time        string `json:"time"`
	Seq         uint64 `json:"seq"`
	ViolationID uint64 `json:"violation_id"`
	Kind        string `json:"kind"`
	Message     string `json:"message"`
	Rule        string `json:"rule"`
	Resource    string `json:"resource"`
	PID         int    `json:"pid"`
	Action      string `json:"action"`
	DryRun      bool   `json:"dry_run"`
	Manual      bool   `json:"manual,omitempty"`
	User        string `json:"user,omitempty"`
	App         string `json:"app,omitempty"`
	Database    string `json:"database,omitempty"`
	ClientAddr  string `json:"client_addr,omitempty"`
	State       string `json:"state,omitempty"`
	Query       string `json:"query,omitempty"`
	BlockingPID int    `json:"blocking_pid,omitempty"`
	// BackendStart and XactStart pin the target on "intent" records, so a
	// recycled PID is distinguishable; they are empty on every other kind.
	BackendStart string `json:"backend_start,omitempty"`
	XactStart    string `json:"xact_start,omitempty"`
}

// kindName maps event kinds to stable snake_case identifiers, decoupled from
// the human-readable strings the TUI displays.
func kindName(k rules.EventKind) string {
	switch k {
	case rules.EventDetected:
		return "detected"
	case rules.EventAction:
		return "action"
	case rules.EventCooldown:
		return "cooldown"
	case rules.EventSent:
		return "sent"
	case rules.EventError:
		return "error"
	case rules.EventClosed:
		return "closed"
	case rules.EventSkipped:
		return "skipped"
	case rules.EventIntent:
		return KindIntent
	}
	return string(k)
}

// KindIntent is the kind of the record written before a gated action is sent
// (see JSONSink.Authorize).
const KindIntent = "intent"

// JSONSink writes one JSON object per violation event to an io.Writer. It
// tracks whether its last write succeeded and doubles as a rules.ActionGate
// that refuses actions it cannot durably record first.
type JSONSink struct {
	mu         sync.Mutex
	w          io.Writer
	syncr      interface{ Sync() error }
	now        func() time.Time
	probeEvery time.Duration
	onHealth   func(healthy bool, err error)

	dirty   bool      // the last write may have left a partial line
	lost    int       // events dropped since the last successful write
	lastLog time.Time // last time a failure was logged

	werr      error     // error of the last write; nil when it succeeded
	serr      error     // error of the last fsync; cleared only by a successful fsync
	stale     error     // set by ObserveReopen when the file could not be reopened
	lastProbe time.Time // last time Authorize attempted a write while unhealthy
}

var (
	_ rules.EventSink  = (*JSONSink)(nil)
	_ rules.ActionGate = (*JSONSink)(nil)
)

// ErrUnhealthy is wrapped by the errors Authorize returns while the audit log
// is failing.
var ErrUnhealthy = errors.New("audit log unhealthy")

// errLogInterval rate-limits repeated failure logs.
const errLogInterval = time.Minute

// DefaultProbeInterval is how often Authorize retries a write while the sink
// is unhealthy; between probes it refuses without touching the writer.
const DefaultProbeInterval = 5 * time.Second

// Option configures a JSONSink.
type Option func(*JSONSink)

// WithClock injects the clock used for probe and log rate limits.
func WithClock(now func() time.Time) Option { return func(s *JSONSink) { s.now = now } }

// WithProbeInterval sets how often Authorize probes a failing writer.
func WithProbeInterval(d time.Duration) Option { return func(s *JSONSink) { s.probeEvery = d } }

// WithHealthObserver registers f to be told each time the sink becomes healthy
// or unhealthy; err is the cause when unhealthy. f runs with the sink's lock
// held, so it must be quick and must not call back into the sink.
func WithHealthObserver(f func(healthy bool, err error)) Option {
	return func(s *JSONSink) { s.onHealth = f }
}

// NewJSONSink returns a sink writing JSON lines to w. Writes are serialized.
// If w also has a Sync() error method it is called after sent, error and
// closed events, the records of what the daemon actually did.
func NewJSONSink(w io.Writer, opts ...Option) *JSONSink {
	s := &JSONSink{w: w, now: time.Now, probeEvery: DefaultProbeInterval}
	s.syncr, _ = w.(interface{ Sync() error })
	for _, o := range opts {
		o(s)
	}
	return s
}

// NewRecord builds the audit record for one violation event.
func NewRecord(v rules.Violation, e rules.ViolationEvent) Record {
	r := Record{
		Time:     e.Time.UTC().Format(time.RFC3339Nano),
		Kind:     kindName(e.Kind),
		Message:  e.Message,
		Rule:     v.RuleName,
		Resource: string(v.ResourceType),
		PID:      v.Target.Backend.PID,
		Action:   v.ActionName,
		// Manual actions run even for dry-run rules, so dry_run reports
		// whether this event's action was actually suppressed.
		DryRun:      v.DryRun && !e.Manual,
		Manual:      e.Manual,
		Seq:         e.Seq,
		ViolationID: v.ID(),
	}
	switch {
	case v.QuerySnap != nil:
		q := v.QuerySnap
		r.User, r.App, r.Database, r.ClientAddr, r.State = q.User, q.App, q.Database, q.ClientAddr, q.State
		r.Query = truncate(q.QueryText, MaxQueryRunes)
	case v.TransactionSnap != nil:
		t := v.TransactionSnap
		r.User, r.App, r.Database, r.ClientAddr, r.State = t.User, t.App, t.Database, t.ClientAddr, t.State
		r.Query = truncate(t.QueryText, MaxQueryRunes)
	case v.LockSnap != nil:
		l := v.LockSnap
		r.User, r.App = l.BlockedUser, l.BlockedApp
		r.Query = truncate(l.BlockedQuery, MaxQueryRunes)
		r.BlockingPID = l.BlockingPID
	}
	return r
}

// ViolationEvent implements rules.EventSink.
func (s *JSONSink) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	r := NewRecord(v, e)
	doSync := false
	switch e.Kind {
	case rules.EventSent, rules.EventError, rules.EventClosed:
		doSync = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.writeLocked(r, doSync)
}

// Authorize implements rules.ActionGate. It durably writes an "intent" record
// (written, then fsynced) for the action about to be sent and returns nil only
// if that succeeded. Any failure, including a writer that cannot fsync,
// refuses the action.
//
// While the sink is unhealthy, Authorize refuses immediately, without touching
// the writer, except for one probe write per probe interval; a probe that
// succeeds restores health and authorizes the action.
func (s *JSONSink) Authorize(_ context.Context, v rules.Violation, intent rules.ViolationEvent) error {
	r := NewRecord(v, intent)
	r.Kind = KindIntent
	switch {
	case v.QuerySnap != nil:
		r.BackendStart = formatTime(v.QuerySnap.BackendStart)
	case v.TransactionSnap != nil:
		r.BackendStart = formatTime(v.TransactionSnap.BackendStart)
		r.XactStart = formatTime(v.TransactionSnap.XactStart)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.syncr == nil {
		return fmt.Errorf("%w: writer cannot fsync", ErrUnhealthy)
	}
	if s.stale != nil {
		return fmt.Errorf("%w: %w", ErrUnhealthy, s.stale)
	}
	now := s.now()
	if cause := s.errLocked(); cause != nil && !s.lastProbe.IsZero() && now.Sub(s.lastProbe) < s.probeEvery {
		return fmt.Errorf("%w: %w", ErrUnhealthy, cause)
	}
	if err := s.writeLocked(r, true); err != nil {
		s.lastProbe = now // a failed attempt starts the wait for the next probe
		return fmt.Errorf("%w: %w", ErrUnhealthy, err)
	}
	return nil
}

// Healthy returns nil while the last write and fsync succeeded and the file is
// not stale from a failed reopen, otherwise the cause.
func (s *JSONSink) Healthy() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errLocked()
}

func (s *JSONSink) errLocked() error {
	if s.stale != nil {
		return s.stale
	}
	if s.werr != nil {
		return s.werr
	}
	return s.serr
}

// ObserveReopen reports the outcome of reopening the underlying file (e.g. on
// SIGHUP). A failed reopen leaves the sink writing to a descriptor that may
// point at a rotated-away or deleted file, so it makes the sink unhealthy
// until a reopen succeeds; ordinary writes cannot clear it.
func (s *JSONSink) ObserveReopen(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.errLocked()
	if err != nil {
		s.stale = fmt.Errorf("reopening audit file: %w", err)
	} else {
		s.stale, s.werr, s.serr = nil, nil, nil
		s.lastProbe = time.Time{}
	}
	s.transitionLocked(before)
}

// writeLocked writes r as one line and, if doSync, fsyncs; s.mu must be held.
// It updates health either way.
func (s *JSONSink) writeLocked(r Record, doSync bool) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err // unreachable: record holds only strings and ints
	}
	b = append(b, '\n')
	if s.dirty {
		// Terminate any partial line so the damage stays confined to it.
		b = append([]byte{'\n'}, b...)
	}
	before := s.errLocked()
	n, err := s.w.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.dirty = true
		s.lost++
		s.logFailure("audit: write failed; events are being lost", err)
		s.werr = err
		s.transitionLocked(before)
		return err
	}
	s.dirty = false
	if s.lost > 0 {
		slog.Info("audit recovered", "lost", s.lost)
		s.lost = 0
		s.lastLog = time.Time{}
	}
	s.werr = nil
	if doSync && s.syncr != nil {
		if err := s.syncr.Sync(); err != nil {
			s.logFailure("audit: sync failed", err)
			s.serr = err
			s.transitionLocked(before)
			return err
		}
		// Only a successful fsync clears a failed one: plain writes only
		// reach the page cache, which says nothing about the disk.
		s.serr = nil
	}
	s.transitionLocked(before)
	return nil
}

// transitionLocked reports a change between healthy and unhealthy, given the
// error state before the change. It logs once per transition, not per event.
func (s *JSONSink) transitionLocked(before error) {
	after := s.errLocked()
	if (before == nil) == (after == nil) {
		return
	}
	if after != nil {
		slog.Error("audit log unhealthy", "err", after)
	} else {
		slog.Info("audit log healthy again")
	}
	if s.onHealth != nil {
		s.onHealth(after == nil, after)
	}
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// logFailure logs at most once per errLogInterval; s.mu must be held.
func (s *JSONSink) logFailure(msg string, err error) {
	if now := s.now(); s.lastLog.IsZero() || now.Sub(s.lastLog) >= errLogInterval {
		s.lastLog = now
		slog.Error(msg, "err", err, "lost", s.lost)
	}
}

// truncate cuts s to at most maxRunes runes, never splitting a character.
func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

// FileSink is an append-only audit file that can be reopened in place (the
// seam for log rotation) and closed on shutdown. It implements io.Writer.
type FileSink struct {
	mu   sync.Mutex
	path string
	f    *os.File
}

// OpenFile opens path for appending, creating it with mode 0600.
func OpenFile(path string) (*FileSink, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // operator-supplied audit path
	if err != nil {
		return nil, err
	}
	return &FileSink{path: path, f: f}, nil
}

// Write implements io.Writer.
func (f *FileSink) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.f.Write(p)
}

// Sync flushes the file to stable storage.
func (f *FileSink) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.f.Sync()
}

// Reopen closes and reopens the file at its path, e.g. after rotation.
func (f *FileSink) Reopen() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	nf, err := os.OpenFile(f.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // operator-supplied audit path
	if err != nil {
		return err
	}
	_ = f.f.Close()
	f.f = nf
	return nil
}

// Close syncs and closes the file.
func (f *FileSink) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	syncErr := f.f.Sync()
	if err := f.f.Close(); err != nil {
		return err
	}
	return syncErr
}
