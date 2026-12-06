// Package health tracks whether the data tusk shows can be trusted. Every
// periodic fetch reports its outcome to one Tracker; the status bar reads a
// Status back, and views use Classify to word what went wrong.
package health

import (
	"sort"
	"sync"
	"time"
)

// Reporter is all a fetcher needs: tell it how a named source's latest fetch
// went. A nil error means success.
type Reporter interface {
	Report(source string, err error)
}

type discard struct{}

func (discard) Report(string, error) {}

// Discard is a Reporter that drops every report.
var Discard Reporter = discard{}

// State is the overall connection health.
type State int

const (
	// Healthy means every live source's latest fetch succeeded.
	Healthy State = iota
	// Degraded means some sources fail while others work, or every source
	// fails for a reason other than connectivity (e.g. permission denied).
	Degraded
	// Disconnected means every live source fails and at least one failure is
	// a connectivity problem (connection or timeout).
	Disconnected
)

func (s State) String() string {
	switch s {
	case Degraded:
		return "degraded"
	case Disconnected:
		return "disconnected"
	default:
		return "healthy"
	}
}

// Failure is one source whose latest fetch failed.
type Failure struct {
	Source  string
	Problem Problem
	// Since is when the source's current run of failures began.
	Since time.Time
}

// Status is a point-in-time reading of a Tracker.
type Status struct {
	State State
	// Failures are the failing sources, sorted by name.
	Failures []Failure
	// LastGood is when any source last fetched successfully; zero if none has.
	LastGood time.Time
	// Sources is how many live sources have reported recently.
	Sources int
}

// Problem is the most telling failure: a connectivity one if there is any,
// otherwise the first by name. ok is false when nothing is failing.
func (s Status) Problem() (Problem, bool) {
	for _, f := range s.Failures {
		if f.Problem.Kind.Connectivity() {
			return f.Problem, true
		}
	}
	if len(s.Failures) > 0 {
		return s.Failures[0].Problem, true
	}
	return Problem{}, false
}

// Age is how long ago data was last good at now; ok is false if never.
func (s Status) Age(now time.Time) (time.Duration, bool) {
	if s.LastGood.IsZero() {
		return 0, false
	}
	return max(0, now.Sub(s.LastGood)), true
}

// DefaultTTL is how long a source's last report counts. It must outlast the
// slowest fetcher's period or its report would lapse between fetches.
const DefaultTTL = 2 * time.Minute

type entry struct {
	at      time.Time // last report
	problem Problem
	failing bool
	since   time.Time // start of the current failure run
}

// Tracker aggregates reports into a Status. It is safe for concurrent use.
//
// A source's report expires after the TTL, so a view the user has left (and
// which therefore stopped fetching) cannot pin the indicator on a failure or a
// success forever; the shared snapshot poller always reports and anchors it.
type Tracker struct {
	now func() time.Time
	ttl time.Duration

	mu       sync.Mutex
	sources  map[string]*entry
	lastGood time.Time
}

// Option configures a Tracker.
type Option func(*Tracker)

// WithClock replaces time.Now, for tests.
func WithClock(now func() time.Time) Option { return func(t *Tracker) { t.now = now } }

// WithTTL sets how long a report counts (default DefaultTTL). Non-positive
// values are ignored.
func WithTTL(d time.Duration) Option {
	return func(t *Tracker) {
		if d > 0 {
			t.ttl = d
		}
	}
}

// NewTracker returns an empty, healthy Tracker.
func NewTracker(opts ...Option) *Tracker {
	t := &Tracker{now: time.Now, ttl: DefaultTTL, sources: make(map[string]*entry)}
	for _, o := range opts {
		o(t)
	}
	return t
}

var _ Reporter = (*Tracker)(nil)

// Report records the outcome of source's latest fetch.
func (t *Tracker) Report(source string, err error) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.sources[source]
	if e == nil {
		e = &entry{}
		t.sources[source] = e
	}
	e.at = now
	if err == nil {
		e.failing = false
		e.problem = Problem{}
		t.lastGood = now
		return
	}
	if !e.failing {
		e.since = now
	}
	e.failing = true
	e.problem = Classify(err)
}

// Status summarizes the live sources.
func (t *Tracker) Status() Status {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	st := Status{LastGood: t.lastGood}
	live := make([]string, 0, len(t.sources))
	var connFails int
	var lastConn time.Time // latest connectivity failure
	for name, e := range t.sources {
		if now.Sub(e.at) > t.ttl {
			delete(t.sources, name)
			continue
		}
		live = append(live, name)
		if e.failing && e.problem.Kind.Connectivity() {
			connFails++
			if e.at.After(lastConn) {
				lastConn = e.at
			}
		}
	}

	// Slow fetchers (tables, indexes) report every 30s, so their last success
	// can be older than an outage that began after it. When several sources
	// fail to connect, a success that predates the latest such failure is
	// superseded, or the indicator would read "degraded" for the whole TTL.
	// One connectivity failure is not enough: a single slow view timing out
	// must not flash DISCONNECTED while the poller is fine.
	superseded := connFails >= 2

	connectivity := false
	for _, name := range live {
		e := t.sources[name]
		if !e.failing && superseded && e.at.Before(lastConn) {
			continue
		}
		st.Sources++
		if e.failing {
			st.Failures = append(st.Failures, Failure{Source: name, Problem: e.problem, Since: e.since})
			connectivity = connectivity || e.problem.Kind.Connectivity()
		}
	}
	sort.Slice(st.Failures, func(i, j int) bool { return st.Failures[i].Source < st.Failures[j].Source })

	switch {
	case len(st.Failures) == 0:
		st.State = Healthy
	case len(st.Failures) == st.Sources && connectivity:
		st.State = Disconnected
	default:
		st.State = Degraded
	}
	return st
}
