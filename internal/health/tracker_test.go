package health_test

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/health"
)

var _ = Describe("Tracker", func() {
	var (
		now time.Time
		t   *health.Tracker
	)
	advance := func(d time.Duration) { now = now.Add(d) }

	denied := &pgconn.PgError{Code: "42501"}
	lost := io.ErrUnexpectedEOF

	BeforeEach(func() {
		now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		t = health.NewTracker(health.WithClock(func() time.Time { return now }), health.WithTTL(time.Minute))
	})

	names := func(st health.Status) []string {
		out := make([]string, 0, len(st.Failures))
		for _, f := range st.Failures {
			out = append(out, f.Source)
		}
		return out
	}

	It("is healthy before anything reports", func() {
		st := t.Status()
		Expect(st.State).To(Equal(health.Healthy))
		Expect(st.Sources).To(BeZero())
		_, ok := st.Age(now)
		Expect(ok).To(BeFalse(), "no good data yet")
		_, ok = st.Problem()
		Expect(ok).To(BeFalse())
	})

	It("stays healthy while every source succeeds, and dates the last good data", func() {
		t.Report("queries", nil)
		advance(5 * time.Second)
		t.Report("locks", nil)
		advance(3 * time.Second)

		st := t.Status()
		Expect(st.State).To(Equal(health.Healthy))
		Expect(st.Sources).To(Equal(2))
		age, ok := st.Age(now)
		Expect(ok).To(BeTrue())
		Expect(age).To(Equal(3 * time.Second))
	})

	It("is degraded when one of several sources fails, and names it", func() {
		t.Report("queries", nil)
		t.Report("locks", lost)
		t.Report("tables", nil)

		st := t.Status()
		Expect(st.State).To(Equal(health.Degraded))
		Expect(names(st)).To(Equal([]string{"locks"}))
		Expect(st.Failures[0].Problem.Kind).To(Equal(health.KindConnection))
	})

	It("is disconnected when every live source fails and one is a connectivity failure", func() {
		t.Report("queries", lost)
		t.Report("transactions", context.DeadlineExceeded)
		t.Report("locks", denied)

		st := t.Status()
		Expect(st.State).To(Equal(health.Disconnected))
		Expect(names(st)).To(Equal([]string{"locks", "queries", "transactions"}), "sorted by name")
		p, ok := st.Problem()
		Expect(ok).To(BeTrue())
		Expect(p.Kind.Connectivity()).To(BeTrue(), "the connectivity failure explains the rest")
	})

	It("is only degraded when every source fails for a non-connectivity reason", func() {
		t.Report("queries", denied)
		t.Report("locks", denied)

		st := t.Status()
		Expect(st.State).To(Equal(health.Degraded))
		p, _ := st.Problem()
		Expect(p.Kind).To(Equal(health.KindPermission))
	})

	It("keeps the last good time across an outage", func() {
		t.Report("queries", nil)
		good := now
		advance(10 * time.Second)
		t.Report("queries", lost)
		advance(20 * time.Second)

		st := t.Status()
		Expect(st.State).To(Equal(health.Disconnected))
		Expect(st.LastGood).To(Equal(good))
		age, _ := st.Age(now)
		Expect(age).To(Equal(30 * time.Second))
	})

	It("records when a failure run began, not when it was last repeated", func() {
		t.Report("queries", lost)
		began := now
		advance(2 * time.Second)
		t.Report("queries", lost)

		Expect(t.Status().Failures[0].Since).To(Equal(began))
	})

	It("recovers as soon as the failing sources succeed again", func() {
		t.Report("queries", nil)
		t.Report("locks", nil)
		advance(time.Second)
		t.Report("queries", lost)
		t.Report("locks", lost)
		Expect(t.Status().State).To(Equal(health.Disconnected))

		advance(time.Second)
		t.Report("queries", nil)
		st := t.Status()
		Expect(st.State).To(Equal(health.Degraded), "one source back is a partial recovery")
		Expect(names(st)).To(Equal([]string{"locks"}))

		t.Report("locks", nil)
		st = t.Status()
		Expect(st.State).To(Equal(health.Healthy))
		Expect(st.Failures).To(BeEmpty())
		age, _ := st.Age(now)
		Expect(age).To(BeZero())
	})

	It("forgets a source that stopped reporting, so a view the user left cannot pin the state", func() {
		t.Report("queries", nil)
		t.Report("tables", denied) // the user opened tables, then left
		Expect(t.Status().State).To(Equal(health.Degraded))

		advance(30 * time.Second)
		t.Report("queries", nil)
		Expect(t.Status().State).To(Equal(health.Degraded), "still within the TTL")

		advance(31 * time.Second)
		t.Report("queries", nil)
		st := t.Status()
		Expect(st.State).To(Equal(health.Healthy))
		Expect(st.Sources).To(Equal(1))
	})

	It("is not fooled by a stale success: a lapsed source cannot hide a total outage", func() {
		t.Report("tables", nil) // visited once, long ago
		advance(2 * time.Minute)
		t.Report("queries", lost)

		Expect(t.Status().State).To(Equal(health.Disconnected))
	})

	It("a slow source's old success does not mask an outage on the rest", func() {
		t.Report("tables", nil) // fetches every 30s
		advance(10 * time.Second)
		t.Report("queries", lost)
		t.Report("locks", lost)

		st := t.Status()
		Expect(st.State).To(Equal(health.Disconnected))
		Expect(names(st)).To(Equal([]string{"locks", "queries"}))
	})

	It("a single connectivity failure is only degraded, however old the other successes", func() {
		t.Report("queries", nil)
		advance(time.Second)
		t.Report("tables", context.DeadlineExceeded)

		Expect(t.Status().State).To(Equal(health.Degraded))
	})

	It("is safe for concurrent reporters and readers", func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 200 {
				t.Report("a", errors.New("x"))
				t.Report("a", nil)
			}
		}()
		for range 200 {
			_ = t.Status()
		}
		<-done
	})

	It("discards reports through health.Discard", func() {
		health.Discard.Report("anything", lost)
	})
})
