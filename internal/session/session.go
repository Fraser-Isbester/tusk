// Package session is the unit tusk swaps when you change profile or database:
// one connection to one server, everything that is bound to it, and the
// teardown that releases all of it in the right order.
//
// A Session owns the pool (a client.Source), any tunnel in front of it, the
// snapshot poller that reads it, the rules engine that evaluates those
// snapshots, the query history and the connection-health tracker. None of
// those may outlive the session or be carried into another one: the engine
// belongs to a profile, the history and health to one server. The TUI holds a
// single *Session at a time and replaces it whole; the startup path in
// cmd/tusk builds its first session through the same constructor.
package session

import (
	"context"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/clipboard"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/watch"
)

const (
	// DefaultViolationTTL is how long the engine keeps a violation on record.
	DefaultViolationTTL = 5 * time.Minute
	// DefaultMaxViolations bounds the engine's violation store.
	DefaultMaxViolations = 1000
	// historySize is how many statements per pid the query history keeps.
	historySize = 50
)

// Parts is what a Session is assembled from. Open fills it for a real server;
// the demo and specs fill it with a simulated or fake source.
type Parts struct {
	// Name is the profile name shown in the header ("cli" for a DSN argument).
	Name string
	// Profile is the configured profile the session was opened from. Its Rules
	// are not compiled here; see Rules.
	Profile config.Profile
	// Database is the database the session is connected to.
	Database string
	// ConnUser is the role the connection runs as.
	ConnUser string
	// Source is the data source the views, poller and engine read.
	Source client.Source
	// Rules are the profile's compiled rules. Empty means no engine until one
	// is added.
	Rules []rules.Rule
	// Refresh is the polling interval; zero means config.DefaultRefreshInterval.
	Refresh time.Duration
	// Clipboard is the resolved clipboard mode for this profile.
	Clipboard clipboard.Mode
	// ExplainOff is set when the profile (or the top level) says `explain: off`.
	ExplainOff bool
	// Demo marks a simulated session (--demo): no real server behind it.
	Demo bool
	// Safety is the profile's protect: limits; nil means rules.DefaultSafety.
	Safety *rules.Safety

	// CloseDB releases the source (the pool). It runs after the poller and
	// the engine have stopped. May be nil.
	CloseDB func()
	// CloseTunnel tears down the tunnel in front of the server. It runs last,
	// after CloseDB. May be nil.
	CloseTunnel func() error
}

// Session is one live connection and everything bound to it. Fields are
// read-only after New except the engine (see Engine, EnsureEngine).
type Session struct {
	Name      string
	Profile   config.Profile
	Database  string
	ConnUser  string
	Readonly  bool
	Refresh   time.Duration
	Clipboard clipboard.Mode
	// ExplainOff removes the EXPLAIN key for this session.
	ExplainOff bool
	Demo       bool
	// Safety is the profile's protect: limits, which the engine and every
	// manual cancel or terminate must pass. ConfirmKills is confirm_kills.
	Safety       rules.Safety
	ConfirmKills bool

	Source  client.Source
	Poller  *watch.Poller
	Health  *health.Tracker
	History *client.QueryHistory

	mu     sync.Mutex
	engine *rules.Engine
	cancel context.CancelFunc

	closeDB     func()
	closeTunnel func() error

	startOnce sync.Once
	closeOnce sync.Once
	closeErr  error
	running   sync.WaitGroup
}

// New assembles a Session from parts. It starts nothing: call Start to begin
// polling, and Close to release everything. If parts has rules the engine is
// built here, bound to parts.Source.
func New(parts Parts) *Session {
	refresh := parts.Refresh
	if refresh <= 0 {
		refresh = config.DefaultRefreshInterval
	}
	// Slow views fetch every 30s at the least; a report must outlive that.
	tracker := health.NewTracker(health.WithTTL(max(health.DefaultTTL, 4*refresh)))
	s := &Session{
		Name:        parts.Name,
		Profile:     parts.Profile,
		Database:    parts.Database,
		ConnUser:    parts.ConnUser,
		Readonly:    parts.Profile.Readonly || (parts.Source != nil && parts.Source.ReadOnly()),
		Refresh:     refresh,
		Clipboard:   parts.Clipboard,
		ExplainOff:  parts.ExplainOff,
		Demo:        parts.Demo,
		Source:      parts.Source,
		Health:      tracker,
		History:     client.NewQueryHistory(historySize),
		closeDB:     parts.CloseDB,
		closeTunnel: parts.CloseTunnel,
	}
	s.Safety = rules.DefaultSafety()
	if parts.Safety != nil {
		s.Safety = *parts.Safety
	}
	s.ConfirmKills = parts.Profile.ConfirmKillsEnabled()
	s.Poller = watch.NewPoller(parts.Source, refresh, watch.WithHealth(tracker))
	if len(parts.Rules) > 0 {
		s.engine = s.newEngine(parts.Rules)
	}
	return s
}

// newEngine builds the session's rules engine with its safety limits and, on
// a readonly session, actions reduced to annotations.
func (s *Session) newEngine(compiled []rules.Rule) *rules.Engine {
	opts := append(rules.EngineOptions(s.Safety, s.Readonly), rules.WithRetention(DefaultViolationTTL, DefaultMaxViolations))
	return rules.NewEngine(compiled, s.Source, opts...)
}

// Engine returns the session's rules engine, nil when its profile has no
// rules.
func (s *Session) Engine() *rules.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.engine
}

// EnsureEngine returns the engine, creating it from compiled when the session
// had none (the first rule added to a profile that had none). The result is
// never nil.
func (s *Session) EnsureEngine(compiled []rules.Rule) *rules.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine == nil {
		s.engine = s.newEngine(compiled)
	}
	return s.engine
}

// Start begins polling and feeding the history and the rules engine. It
// returns at once and runs once; later calls do nothing.
func (s *Session) Start() {
	s.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // cancel is stored and called by Close
		s.mu.Lock()
		s.cancel = cancel
		s.mu.Unlock()

		// Subscribe before the poller runs so the first snapshot is not missed.
		snaps, unsubscribe := s.Poller.Subscribe()
		s.running.Add(2)
		go func() {
			defer s.running.Done()
			s.Poller.Run(ctx)
		}()
		go func() {
			defer s.running.Done()
			defer unsubscribe()
			for {
				select {
				case snap, ok := <-snaps:
					if !ok {
						return
					}
					s.consume(ctx, snap)
				case <-ctx.Done():
					return
				}
			}
		}()
	})
}

// consume does the per-snapshot work that is not tied to a view: history and
// rules evaluation each run exactly once per snapshot, however many views are
// subscribed. A failed fetch records nothing for that resource.
func (s *Session) consume(ctx context.Context, snap watch.Snapshot) {
	if snap.QueriesErr == nil {
		s.History.RecordAll(snap.Queries)
	}
	if snap.TransactionsErr == nil {
		s.History.RecordTransactions(snap.Transactions)
	}
	if e := s.Engine(); e != nil {
		e.Evaluate(ctx, snap)
	}
}

// Close releases the session, once, in dependency order: the poller and the
// engine's evaluation loop stop first (and are waited for, so nothing is mid
// query), then the pool closes, and the tunnel closes last. It is safe to call
// without Start and more than once; every call returns the first result.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		// A Start that has not run yet never will; one that is running has
		// finished setting cancel once this returns.
		s.startOnce.Do(func() {})
		s.mu.Lock()
		cancel := s.cancel
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		s.running.Wait()
		if s.closeDB != nil {
			s.closeDB()
		}
		if s.closeTunnel != nil {
			s.closeErr = s.closeTunnel()
		}
	})
	return s.closeErr
}
