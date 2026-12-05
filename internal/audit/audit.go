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

// record is one audit line. Field names are a stable, documented contract.
type record struct {
	Time        string `json:"time"`
	Kind        string `json:"kind"`
	Message     string `json:"message"`
	Rule        string `json:"rule"`
	Resource    string `json:"resource"`
	PID         int    `json:"pid"`
	Action      string `json:"action"`
	DryRun      bool   `json:"dry_run"`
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
	mu     sync.Mutex
	w      io.Writer
	failed bool
}

var _ rules.EventSink = (*JSONSink)(nil)

// NewJSONSink returns a sink writing JSON lines to w. Writes are serialized.
func NewJSONSink(w io.Writer) *JSONSink { return &JSONSink{w: w} }

// ViolationEvent implements rules.EventSink.
func (s *JSONSink) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	r := record{
		Time:     e.Time.UTC().Format(time.RFC3339Nano),
		Kind:     kindName(e.Kind),
		Message:  e.Message,
		Rule:     v.RuleName,
		Resource: string(v.ResourceType),
		PID:      v.PID,
		Action:   v.ActionName,
		DryRun:   v.DryRun,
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

	b, err := json.Marshal(r)
	if err != nil {
		return // unreachable: record holds only strings and ints
	}
	b = append(b, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.w.Write(b); err != nil && !s.failed {
		// Once: a full disk would otherwise log on every event.
		s.failed = true
		slog.Error("audit: write failed; further write errors are suppressed", "err", err)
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
