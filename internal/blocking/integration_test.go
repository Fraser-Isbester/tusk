package blocking_test

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// These specs build the forest from a real snapshot of a real server, with
// real sessions holding and waiting on locks. Nothing here asserts on server
// message text, so they hold on every supported Postgres version.
var _ = Describe("BuildForest against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx    context.Context
		tmp    *pgtest.TempDB
		poller *snapshot.Poller
	)

	client := func(app string) (*pgx.Conn, int) {
		GinkgoHelper()
		conn, err := pgtest.Client(ctx, tmp.DSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		return conn, int(conn.PgConn().PID())
	}
	exec := func(conn *pgx.Conn, sql string) {
		GinkgoHelper()
		_, err := conn.Exec(ctx, sql)
		Expect(err).NotTo(HaveOccurred())
	}

	// forest builds from a snapshot whose fetch began after the call. Refresh
	// is asynchronous and Latest may be the snapshot from before the caller's
	// last change, so a bare Refresh+Latest can read the past. A snapshot
	// stamped after start may still have begun fetching before it; the next
	// one, requested after that, cannot have.
	forest := func() []*blocking.Node {
		GinkgoHelper()
		start := time.Now()
		var snap snapshot.Snapshot
		for pass := 0; pass < 2; pass++ {
			deadline := time.Now().Add(10 * time.Second)
			for {
				poller.Refresh()
				s, ok := poller.Latest()
				if ok && s.At.After(start) && s.Err() == nil {
					snap, start = s, s.At
					break
				}
				if time.Now().After(deadline) {
					Fail("no healthy snapshot arrived")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		return blocking.BuildForest(snap.Locks, snap.Queries, snap.Transactions)
	}
	find := func(f []*blocking.Node, pid int) *blocking.Node {
		var got *blocking.Node
		blocking.Walk(f, func(n *blocking.Node, _ int) {
			if n.PID == pid && !n.Duplicate && got == nil {
				got = n
			}
		})
		return got
	}
	childPIDs := func(n *blocking.Node) []int {
		if n == nil {
			return nil
		}
		var out []int
		for _, c := range n.Children {
			out = append(out, c.PID)
		}
		return out
	}
	// shapeOf reports whether pid is a root whose only child is child, whose
	// only child is grand.
	chainIs := func(f []*blocking.Node, root, mid, leaf int) bool {
		r := find(f, root)
		if r == nil || r.Link != nil || len(r.Children) != 1 || r.Children[0].PID != mid {
			return false
		}
		m := r.Children[0]
		return len(m.Children) == 1 && m.Children[0].PID == leaf && len(m.Children[0].Children) == 0
	}

	BeforeAll(func() {
		ctx = context.Background()
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		var err error
		tmp, err = pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })

		database, err := db.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)

		setup, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_setup")
		Expect(err).NotTo(HaveOccurred())
		exec(setup, `
			CREATE TABLE rows_t (id int PRIMARY KEY, v int NOT NULL DEFAULT 0);
			INSERT INTO rows_t SELECT g FROM generate_series(1, 10) g;
		`)
		Expect(setup.Close(ctx)).To(Succeed())

		poller = snapshot.NewPoller(database, time.Hour)
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); poller.Run(runCtx) }()
		DeferCleanup(func() { cancel(); <-done })
	})

	It("shows a three-level chain and a second independent root, then re-roots when the first root commits", func() {
		// A holds a row lock and sits idle in its transaction.
		a, aPID := client(pgtest.UniqueName("chain_a"))
		exec(a, "BEGIN; UPDATE rows_t SET v = 1 WHERE id = 1")
		// B holds a different row, then waits on A's.
		b, bPID := client(pgtest.UniqueName("chain_b"))
		exec(b, "BEGIN; UPDATE rows_t SET v = 1 WHERE id = 2")
		bDone := pgtest.Background(ctx, b, "UPDATE rows_t SET v = 2 WHERE id = 1")
		// C waits on B's row.
		c, cPID := client(pgtest.UniqueName("chain_c"))
		cDone := pgtest.Background(ctx, c, "UPDATE rows_t SET v = 3 WHERE id = 2")
		// D and E: an independent, smaller pile-up.
		d, dPID := client(pgtest.UniqueName("other_d"))
		exec(d, "BEGIN; UPDATE rows_t SET v = 1 WHERE id = 5")
		e, ePID := client(pgtest.UniqueName("other_e"))
		eDone := pgtest.Background(ctx, e, "UPDATE rows_t SET v = 2 WHERE id = 5")

		Eventually(func() bool {
			f := forest()
			return chainIs(f, aPID, bPID, cPID) && len(childPIDs(find(f, dPID))) == 1
		}).WithTimeout(15 * time.Second).WithPolling(100 * time.Millisecond).Should(BeTrue())

		f := forest()
		root := find(f, aPID)
		Expect(root.State).To(Equal("idle in transaction"))
		Expect(root.IdleInTransaction()).To(BeTrue())
		Expect(root.Missing).To(BeFalse())
		Expect(root.BackendStart).NotTo(BeZero())
		Expect(root.TxnAge).To(BeNumerically(">", 0), "root transaction age comes from the transactions snapshot")
		Expect(root.Query).To(ContainSubstring("rows_t"), "the last statement of an idle session")
		Expect(root.Blocked).To(Equal(2))

		mid := find(f, bPID)
		Expect(mid.Link).NotTo(BeNil())
		Expect(mid.Link.BlockingPID).To(Equal(aPID))
		Expect(mid.LockType).To(Equal("transactionid"))
		Expect(mid.Blocked).To(Equal(1))
		Expect(mid.Wait).To(BeNumerically(">=", 0))
		Expect(find(f, cPID).Link.BlockingPID).To(Equal(bPID))
		Expect(root.LongestWait).To(BeNumerically(">=", find(f, cPID).Wait))

		// Ordering: the bigger pile-up comes first among our two roots.
		idx := map[int]int{}
		for i, r := range f {
			idx[r.PID] = i
		}
		Expect(idx).To(And(HaveKey(aPID), HaveKey(dPID)))
		Expect(idx[aPID]).To(BeNumerically("<", idx[dPID]))
		Expect(find(f, dPID).Blocked).To(Equal(1))
		Expect(childPIDs(find(f, dPID))).To(Equal([]int{ePID}))

		// A commits: B is no longer blocked, so B becomes the root of B -> C.
		exec(a, "COMMIT")
		Eventually(bDone).WithTimeout(10 * time.Second).Should(Receive(BeNil()))
		// B's statement finished but its transaction is open, so it still holds
		// its row and C still waits on it.
		Eventually(func() bool {
			f := forest()
			r := find(f, bPID)
			return r != nil && r.Link == nil && len(r.Children) == 1 && r.Children[0].PID == cPID && find(f, aPID) == nil &&
				r.IdleInTransaction()
		}).WithTimeout(15 * time.Second).WithPolling(100 * time.Millisecond).Should(BeTrue())

		exec(b, "COMMIT")
		Eventually(cDone).WithTimeout(10 * time.Second).Should(Receive(BeNil()))
		exec(c, "COMMIT")
		exec(d, "COMMIT")
		Eventually(eDone).WithTimeout(10 * time.Second).Should(Receive(BeNil()))
		exec(e, "COMMIT")
		Eventually(func() bool {
			f := forest()
			return find(f, aPID) == nil && find(f, dPID) == nil && find(f, bPID) == nil
		}).WithTimeout(15 * time.Second).WithPolling(100 * time.Millisecond).Should(BeTrue())
	})

	It("names the relation a table-level waiter is stuck on", func() {
		holder, holderPID := client(pgtest.UniqueName("rel_holder"))
		waiter, waiterPID := client(pgtest.UniqueName("rel_waiter"))
		exec(holder, "BEGIN; LOCK TABLE rows_t IN ACCESS EXCLUSIVE MODE")
		done := pgtest.Background(ctx, waiter, "SELECT count(*) FROM rows_t")

		Eventually(func() bool {
			n := find(forest(), waiterPID)
			return n != nil && n.Link != nil
		}).WithTimeout(15 * time.Second).WithPolling(100 * time.Millisecond).Should(BeTrue())
		n := find(forest(), waiterPID)
		Expect(n.LockType).To(Equal("relation"))
		Expect(n.Relation).To(ContainSubstring("rows_t"))
		Expect(find(forest(), holderPID).Link).To(BeNil())

		exec(holder, "ROLLBACK")
		Eventually(done).WithTimeout(10 * time.Second).Should(Receive(BeNil()))
	})

	It("shows waiters stuck behind a prepared transaction under a PID 0 root", func() {
		admin, _ := client(pgtest.UniqueName("prep_admin"))
		var maxPrepared string
		Expect(admin.QueryRow(ctx, "SELECT current_setting('max_prepared_transactions')").Scan(&maxPrepared)).To(Succeed())
		if maxPrepared == "0" {
			Skip("max_prepared_transactions is 0 on this server")
		}
		gid := pgtest.UniqueName("tusk_gid")
		exec(admin, "BEGIN; UPDATE rows_t SET v = 9 WHERE id = 7; PREPARE TRANSACTION '"+gid+"'")
		DeferCleanup(func() { _, _ = admin.Exec(context.Background(), "ROLLBACK PREPARED '"+gid+"'") })

		waiter, waiterPID := client(pgtest.UniqueName("prep_waiter"))
		done := pgtest.Background(ctx, waiter, "UPDATE rows_t SET v = 1 WHERE id = 7")

		Eventually(func() bool {
			n := find(forest(), waiterPID)
			return n != nil && n.Link != nil && n.Link.BlockingPID == 0
		}).WithTimeout(15 * time.Second).WithPolling(100 * time.Millisecond).Should(BeTrue())
		var root *blocking.Node
		for _, r := range forest() {
			if r.PID == 0 {
				root = r
			}
		}
		Expect(root).NotTo(BeNil())
		Expect(root.Prepared).To(BeTrue())
		Expect(childPIDs(root)).To(ContainElement(waiterPID))

		exec(admin, "ROLLBACK PREPARED '"+gid+"'")
		Eventually(done).WithTimeout(10 * time.Second).Should(Receive(BeNil()))
	})
})
