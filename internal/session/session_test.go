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

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/db/dbtest"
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
	dbtest.Fake
	log *log
}

func (p *pollSource) GetActiveQueries(ctx context.Context) ([]db.Query, error) {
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
			p.Rules = compile(`state == "active"`)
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
			p.Rules = compile(`state == "active"`)
			s := session.New(p)
			Expect(s.Engine()).NotTo(BeNil())
			Expect(s.Engine().Rules()).To(HaveLen(1))
		})

		It("does not exist for a profile without rules until one is added", func() {
			s := session.New(parts())
			Expect(s.Engine()).To(BeNil())
			e := s.EnsureEngine(compile(`state == "active"`))
			Expect(e).NotTo(BeNil())
			Expect(s.EnsureEngine(nil)).To(BeIdenticalTo(e))
		})

		It("evaluates snapshots of its own session only", func() {
			src.Queries = []db.Query{{ResourceBase: db.ResourceBase{PID: 7, State: "active"}, QueryText: "select 1"}}
			p := parts()
			p.Rules = compile(`state == "active"`)
			s := session.New(p)
			s.Start()
			DeferCleanup(s.Close)
			Eventually(func() int { return len(s.Engine().RecentViolations()) }).Should(BeNumerically(">=", 1))
			Expect(s.Engine().RecentViolations()[0].PID).To(Equal(7))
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

func compile(when string) []rules.Rule {
	r, err := rules.BuildRules([]rules.RuleConfig{{Name: "r", Resource: "query", When: when, Action: "log"}}, true)
	Expect(err).NotTo(HaveOccurred())
	return r
}

// blockingSource blocks its first poll until released, ignoring ctx the way a
// slow statement does.
type blockingSource struct {
	dbtest.Fake
	log     *log
	release chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (b *blockingSource) GetActiveQueries(ctx context.Context) ([]db.Query, error) {
	b.once.Do(func() {
		b.entered <- struct{}{}
		<-b.release
	})
	return nil, nil
}
