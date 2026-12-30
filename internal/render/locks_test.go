package render

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var _ Renderer[client.Lock] = Locks{}

var _ = Describe("Locks", func() {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// waiting is pid 4302 waiting on pid 4301 for a lock on orders.
	waiting := func() client.Lock {
		return client.Lock{
			BlockedPID:          4302,
			BlockingPID:         4301,
			BlockedStart:        start,
			BlockingStart:       start.Add(time.Minute),
			BlockingXactStart:   start.Add(2 * time.Minute),
			BlockedUser:         "alice",
			BlockingUser:        "bob",
			BlockedApp:          "psql",
			BlockingApp:         "pgbench",
			BlockedBackendType:  "client backend",
			BlockingBackendType: "client backend",
			LockType:            "relation",
			Mode:                "ShareLock",
			Relation:            "orders",
			WaitDuration:        65*time.Second + 400*time.Millisecond,
			BlockedQuery:        "UPDATE orders SET paid = true",
			BlockingQuery:       "LOCK TABLE orders",
		}
	}
	// rowOf renders one pair as a paint does.
	rowOf := func(l client.Lock) model1.Row {
		GinkgoHelper()
		var row model1.Row
		Expect(Locks{}.Render(l, &row)).To(BeTrue(), "every pair is shown")
		return row
	}
	texts := func(row model1.Row) []string {
		out := make([]string, len(row.Cells))
		for i, c := range row.Cells {
			out[i] = c.Text
		}
		return out
	}

	It("has the columns BLOCKED, BLOCKER, TYPE, MODE, WAIT and BLOCKER APP, with the app taking the spare width", func() {
		Expect(Locks{}.Header()).To(Equal(model1.Header{
			{Name: "BLOCKED"}, {Name: "BLOCKER"}, {Name: "TYPE"}, {Name: "MODE"}, {Name: "WAIT"},
			{Name: "BLOCKER APP", Expand: true},
		}))
	})

	It("draws both pids, the lock type and mode, the wait so far and the blocker's application", func() {
		Expect(texts(rowOf(waiting()))).To(Equal([]string{"4302", "4301", "relation", "ShareLock", "1m5s", "pgbench"}))
	})

	It("draws every cell yellow, with no attributes", func() {
		row := rowOf(waiting())

		Expect(row.Cells).To(HaveLen(6))
		for _, c := range row.Cells {
			Expect(c.Color).To(Equal(theme.ColorYellow), c.Text)
			Expect(c.Attrs).To(BeZero(), c.Text)
		}
	})

	It("draws text as it is, without escaping what looks like a color tag", func() {
		l := waiting()
		l.BlockingApp = "x[red]y"

		Expect(texts(rowOf(l))[5]).To(Equal("x[red]y"))
	})

	It("gives a row no match values: a filter reads the six cells", func() {
		Expect(rowOf(waiting()).Match).To(BeNil())
	})

	Describe("the identity of a row", func() {
		// same reports whether the cursor would take two pairs for one row.
		// It compares as the cursor restore does, with ==, which would panic
		// on an identity that is not comparable.
		same := func(a, b client.Lock) bool {
			GinkgoHelper()
			return rowOf(a).ID == rowOf(b).ID
		}

		It("is the same for the same wait on the next refresh, whatever else moved on", func() {
			later := waiting()
			later.WaitDuration += 2 * time.Second
			later.BlockedUser, later.BlockingUser = "carol", "dave"
			later.BlockedApp, later.BlockingApp = "rails", "sidekiq"
			later.BlockedBackendType, later.BlockingBackendType = "", ""
			later.Relation = ""
			later.BlockedQuery, later.BlockingQuery = "", "COMMIT"

			Expect(same(later, waiting())).To(BeTrue())
		})

		It("does not depend on the time zone the start times were read in", func() {
			zone := time.FixedZone("UTC+2", 2*60*60)
			moved := waiting()
			moved.BlockedStart = moved.BlockedStart.In(zone)
			moved.BlockingStart = moved.BlockingStart.In(zone)
			moved.BlockingXactStart = moved.BlockingXactStart.In(zone)

			Expect(same(moved, waiting())).To(BeTrue())
		})

		// Postgres tells start times to the microsecond, and a pid or a lock
		// can be taken again within the second, so that is how closely the
		// identity has to tell two of them apart.
		DescribeTable("changes with who waits on whom, and for what",
			func(change func(*client.Lock)) {
				other := waiting()
				change(&other)

				Expect(same(other, waiting())).To(BeFalse())
			},
			Entry("another session waits", func(l *client.Lock) { l.BlockedPID = 4303 }),
			Entry("the waiting pid now belongs to a new backend", func(l *client.Lock) { l.BlockedStart = l.BlockedStart.Add(time.Microsecond) }),
			Entry("another session blocks", func(l *client.Lock) { l.BlockingPID = 4300 }),
			Entry("the blocking pid now belongs to a new backend", func(l *client.Lock) { l.BlockingStart = l.BlockingStart.Add(time.Microsecond) }),
			Entry("the blocker holds the lock in a new transaction", func(l *client.Lock) { l.BlockingXactStart = l.BlockingXactStart.Add(time.Microsecond) }),
			Entry("another kind of lock", func(l *client.Lock) { l.LockType = "transactionid" }),
			Entry("another lock mode", func(l *client.Lock) { l.Mode = "AccessExclusiveLock" }),
		)
	})

	It("neither sorts nor keeps rows that ended", func() {
		var r any = Locks{}
		_, sorts := r.(Sorter[client.Lock])
		_, keeps := r.(HistoryRenderer[client.Lock])

		Expect(sorts).To(BeFalse())
		Expect(keeps).To(BeFalse())
	})
})
