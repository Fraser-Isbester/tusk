package session_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
)

// log records the order things happen in across goroutines.
type log struct {
	mu     sync.Mutex
	events []string
}

func (l *log) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *log) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// pollSource is a fake whose every poll is written to the log.
type pollSource struct {
	clienttest.Fake
	log *log
}

func (p *pollSource) GetActiveQueries(ctx context.Context) ([]client.Query, error) {
	p.log.add("poll")
	return p.Fake.GetActiveQueries(ctx)
}

var _ = Describe("Session", func() {
	var (
		l   *log
		src *pollSource
	)

	BeforeEach(func() {
		l = &log{}
		src = &pollSource{log: l}
	})

	parts := func() session.Parts {
		return session.Parts{
			Name:        "dev",
			Source:      src,
			Refresh:     config.MinRefreshInterval,
			CloseDB:     func() { l.add("db") },
			CloseTunnel: func() error { l.add("tunnel"); return nil },
		}
	}

	Describe("Close", func() {
		It("stops polling before the pool closes, and closes the tunnel last", func() {
			s := session.New(parts())
			s.Start()
			Eventually(l.snapshot).Should(ContainElement("poll"))

			Expect(s.Close()).To(Succeed())

			events := l.snapshot()
			Expect(events[len(events)-2:]).To(Equal([]string{"db", "tunnel"}))
			// Nothing polls once the pool is gone.
			Expect(events[:len(events)-2]).NotTo(ContainElement("db"))
			Consistently(l.snapshot, 3*config.MinRefreshInterval).Should(HaveLen(len(events)))
		})

		It("waits for an in-flight fetch before closing the pool", func() {
			release := make(chan struct{})
			slow := &blockingSource{log: l, release: release, entered: make(chan struct{}, 1)}
			p := parts()
			p.Source = slow
			s := session.New(p)
			s.Start()
			Eventually(slow.entered).Should(Receive())

			closed := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				_ = s.Close()
				close(closed)
			}()
			// The poll is still in flight, so the pool must still be open.
			Consistently(closed, 150*time.Millisecond).ShouldNot(BeClosed())
			Expect(l.snapshot()).NotTo(ContainElement("db"))

			close(release)
			Eventually(closed).Should(BeClosed())
			Expect(l.snapshot()[len(l.snapshot())-2:]).To(Equal([]string{"db", "tunnel"}))
		})

		It("is idempotent and returns the tunnel's error every time", func() {
			boom := errors.New("tunnel stuck")
			p := parts()
			p.CloseTunnel = func() error { l.add("tunnel"); return boom }
			s := session.New(p)
			s.Start()

			Expect(s.Close()).To(MatchError(boom))
			Expect(s.Close()).To(MatchError(boom))
			Expect(countOf(l.snapshot(), "tunnel")).To(Equal(1))
			Expect(countOf(l.snapshot(), "db")).To(Equal(1))
		})

		It("releases the pool and tunnel of a session that never started", func() {
			s := session.New(parts())
			Expect(s.Close()).To(Succeed())
			Expect(l.snapshot()).To(Equal([]string{"db", "tunnel"}))
			s.Start() // after Close, Start must not resurrect anything
			Consistently(l.snapshot, 100*time.Millisecond).Should(Equal([]string{"db", "tunnel"}))
		})

		It("leaves no goroutine behind", func() {
			ids := gleak.Goroutines()
			p := parts()
			p.Rules = compile()
			s := session.New(p)
			s.Start()
			Eventually(l.snapshot).Should(ContainElement("poll"))
			Expect(s.Close()).To(Succeed())
			Eventually(gleak.Goroutines).ShouldNot(gleak.HaveLeaked(ids))
		})
	})

	Describe("the engine", func() {
		It("belongs to the session and is bound to its source", func() {
			p := parts()
			p.Rules = compile()
			s := session.New(p)
			Expect(s.Engine()).NotTo(BeNil())
			Expect(s.Engine().Rules()).To(HaveLen(1))
		})

		It("does not exist for a profile without rules until one is added", func() {
			s := session.New(parts())
			Expect(s.Engine()).To(BeNil())
			e := s.EnsureEngine(compile())
			Expect(e).NotTo(BeNil())
			Expect(s.EnsureEngine(nil)).To(BeIdenticalTo(e))
		})

		It("evaluates snapshots of its own session only", func() {
			src.Queries = []client.Query{{ResourceBase: client.ResourceBase{PID: 7, State: "active"}, QueryText: "select 1"}}
			p := parts()
			p.Rules = compile()
			s := session.New(p)
			s.Start()
			DeferCleanup(s.Close)
			Eventually(func() int { return len(s.Engine().RecentViolations()) }).Should(BeNumerically(">=", 1))
			Expect(s.Engine().RecentViolations()[0].Target.Backend.PID).To(Equal(7))
		})

		It("keeps violations open and takes no action while the activity fetch fails", func() {
			flaky := &flakySource{queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 7, State: "active"}}}}
			p := parts()
			p.Source = flaky
			p.Rules = cooldownRule()
			s := session.New(p)
			s.Start()
			DeferCleanup(s.Close)
			e := s.Engine()

			sent := []rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent}
			Eventually(func() [][]rules.EventKind { return kindsOf(e.RecentViolations()) }).WithTimeout(5 * time.Second).
				Should(Equal([][]rules.EventKind{sent}))

			// Query and lock reads fail, as on a dropped connection. Wait until
			// the session has consumed a snapshot from a poll that ran wholly
			// in this mode: Hub.Publish is latest-wins, so counting polls alone
			// would not prove a failed snapshot was ever evaluated.
			base := flaky.setErr(errors.New("connection reset"))
			Eventually(func() bool { return flaky.consumed(s.History, true, base) }).WithTimeout(5 * time.Second).Should(BeTrue())
			Expect(kindsOf(e.RecentViolations())).To(Equal([][]rules.EventKind{sent}))
			Expect(e.ViolatedPIDs()).To(HaveKey(7))

			// Recovered: still the same violation, still cooling down.
			base = flaky.setErr(nil)
			Eventually(func() bool { return flaky.consumed(s.History, false, base) }).WithTimeout(5 * time.Second).Should(BeTrue())
			Expect(kindsOf(e.RecentViolations())).To(Equal([][]rules.EventKind{sent}))

			// A successful tick without the query closes it as usual.
			flaky.setQueries(nil)
			Eventually(func() [][]rules.EventKind { return kindsOf(e.RecentViolations()) }).WithTimeout(5 * time.Second).
				Should(Equal([][]rules.EventKind{{rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent, rules.EventClosed}}))
		})
	})

	It("takes the readonly setting from the profile", func() {
		p := parts()
		p.Profile = config.Profile{Readonly: true}
		Expect(session.New(p).Readonly).To(BeTrue())
	})
})

func countOf(ss []string, s string) int {
	n := 0
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}

func compile() []rules.Rule {
	r, err := rules.BuildRules([]rules.RuleConfig{{Name: "r", Resource: "query", When: `state == "active"`, Action: "log"}}, true)
	Expect(err).NotTo(HaveOccurred())
	return r
}

// blockingSource blocks its first poll until released, ignoring ctx the way a
// slow statement does.
type blockingSource struct {
	clienttest.Fake
	log     *log
	release chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (b *blockingSource) GetActiveQueries(ctx context.Context) ([]client.Query, error) {
	b.once.Do(func() {
		b.entered <- struct{}{}
		<-b.release
	})
	return nil, nil
}

// cooldownRule acts once per violation (log, so no database round trip) and
// then cools down for longer than any spec runs.
func cooldownRule() []rules.Rule {
	r, err := rules.BuildRules([]rules.RuleConfig{{Name: "r", Resource: "query", When: `state == "active"`, Action: "log", Cooldown: "1h"}}, false)
	Expect(err).NotTo(HaveOccurred())
	return r
}

func kindsOf(vs []rules.Violation) [][]rules.EventKind {
	out := make([][]rules.EventKind, 0, len(vs))
	for _, v := range vs {
		kinds := make([]rules.EventKind, 0, len(v.Events))
		for _, ev := range v.Events {
			kinds = append(kinds, ev.Kind)
		}
		out = append(out, kinds)
	}
	return out
}

// flakySource fails query and lock reads while err is set. Transaction reads
// always succeed with one probe transaction per poll, whose PID encodes the
// mode and poll number, so a spec can see in the session's history which
// polls' snapshots were consumed. Safe to change while the poller reads it.
type flakySource struct {
	clienttest.Fake
	mu      sync.Mutex
	queries []client.Query
	err     error
	polls   int
}

const (
	probeGood   = 1_000_000
	probeFailed = 2_000_000
)

// setErr switches mode and returns the poll count at the switch.
func (f *flakySource) setErr(err error) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
	return f.polls
}

func (f *flakySource) setQueries(q []client.Query) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = q
}

// consumed reports whether h holds the probe of a poll in the given mode that
// started after the switch at base. The poll in flight at the switch may mix
// modes, so it is skipped.
func (f *flakySource) consumed(h *client.QueryHistory, failed bool, base int) bool {
	f.mu.Lock()
	n := f.polls
	f.mu.Unlock()
	tag := probeGood
	if failed {
		tag = probeFailed
	}
	for i := base + 2; i <= n; i++ {
		if len(h.Get(tag+i, time.Time{})) > 0 {
			return true
		}
	}
	return false
}

func (f *flakySource) GetActiveQueries(context.Context) ([]client.Query, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.queries, nil
}

func (f *flakySource) GetTransactions(context.Context) ([]client.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	tag := probeGood
	if f.err != nil {
		tag = probeFailed
	}
	probe := client.Transaction{ResourceBase: client.ResourceBase{PID: tag + f.polls, State: "idle"}, QueryText: "probe"}
	return []client.Transaction{probe}, nil
}

func (f *flakySource) GetLocks(context.Context) ([]client.Lock, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return nil, f.err
}
