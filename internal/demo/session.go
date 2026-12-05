package demo

import (
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/clipboard"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
)

// ProfileName is the profile name the demo session carries.
const ProfileName = "demo"

// StepEvery is the real time between virtual seconds.
const StepEvery = time.Second

// Rules are the demo's rules. All three are dry runs: they record violations
// and the log shows what would have happened, and a person can still fire the
// action by hand from the violation's Activity pane (which acts on the
// simulation).
func Rules() []rules.RuleConfig {
	return []rules.RuleConfig{
		{Name: "idle-in-txn-20s", DryRun: true, Resource: "transaction",
			When: `state == "idle in transaction" && xact_duration > duration("20s")`, Action: "terminate"},
		{Name: "slow-query-30s", DryRun: true, Resource: "query",
			When: `state == "active" && wait_event_type != "Lock" && user != "(system)" && duration > duration("30s")`, Action: "cancel"},
		{Name: "long-lock-wait-15s", DryRun: true, Resource: "lock",
			When: `wait_duration > duration("15s")`, Action: "log"},
	}
}

// NewSession is the demo session: a simulated server seeded with seed, the demo
// rules (polled every refresh; 0 means the default), and a driver that advances
// the simulation one virtual second per real
// second until the session closes. It reads no configuration and opens no
// connection.
func NewSession(seed int64, refresh time.Duration) (*session.Session, error) {
	cfgs := Rules()
	compiled, err := rules.BuildRules(cfgs, false)
	if err != nil {
		return nil, err
	}
	// Anchored to the wall clock: the views age rows against time.Now.
	sim := NewAt(seed, time.Now().UTC().Truncate(time.Second))
	stop := sim.Drive(StepEvery)
	return session.New(session.Parts{
		Name:      ProfileName,
		Profile:   config.Profile{Database: "appdb", Rules: cfgs},
		Database:  "appdb",
		ConnUser:  "demo",
		Source:    sim,
		Rules:     compiled,
		Refresh:   refresh,
		Clipboard: clipboard.Auto,
		Demo:      true,
		CloseDB:   stop,
	}), nil
}

// Drive advances the simulation by one virtual second every interval until the
// returned stop function runs, which waits for the driver to exit. stop is
// idempotent.
func (s *Sim) Drive(interval time.Duration) (stop func()) {
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.Step(time.Second)
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(done) })
		<-exited
	}
}
