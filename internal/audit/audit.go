// Package audit persists rules.Violation events as JSON lines. It lives apart
// from internal/rules so the engine stays free of I/O and encoding concerns.
package audit

import (
	"encoding/json"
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
	}
	return string(k)
}

// JSONSink writes one JSON object per violation event to an io.Writer.
type JSONSink struct {
	mu    sync.Mutex
	w     io.Writer
	syncr interface{ Sync() error }
	now   func() time.Time

	dirty   bool      // the last write may have left a partial line
	lost    int       // events dropped since the last successful write
	lastLog time.Time // last time a failure was logged
}

var _ rules.EventSink = (*JSONSink)(nil)

// errLogInterval rate-limits repeated failure logs.
const errLogInterval = time.Minute

// NewJSONSink returns a sink writing JSON lines to w. Writes are serialized.
// If w also has a Sync() error method it is called after sent, error and
// closed events, the records of what the daemon actually did.
func NewJSONSink(w io.Writer) *JSONSink {
	s := &JSONSink{w: w, now: time.Now}
	s.syncr, _ = w.(interface{ Sync() error })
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
		PID:      v.PID,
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
	b, err := json.Marshal(r)
	if err != nil {
		return // unreachable: record holds only strings and ints
	}
	b = append(b, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty {
		// Terminate any partial line so the damage stays confined to it.
		b = append([]byte{'\n'}, b...)
	}
	n, err := s.w.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.dirty = true
		s.lost++
		s.logFailure("audit: write failed; events are being lost", err)
		return
	}
	s.dirty = false
	if s.lost > 0 {
		slog.Info("audit recovered", "lost", s.lost)
		s.lost = 0
		s.lastLog = time.Time{}
	}
	switch e.Kind {
	case rules.EventSent, rules.EventError, rules.EventClosed:
		if s.syncr != nil {
			if err := s.syncr.Sync(); err != nil {
				s.logFailure("audit: sync failed", err)
			}
		}
	}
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
