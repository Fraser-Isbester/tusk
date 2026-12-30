package blocking_test

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/client"
)

// lk is "blocker blocks blocked, who has waited w seconds".
func lk(blocker, blocked int, w int) client.Lock {
	return client.Lock{
		BlockingPID: blocker, BlockedPID: blocked,
		BlockingUser: fmt.Sprintf("u%d", blocker), BlockedUser: fmt.Sprintf("u%d", blocked),
		LockType: "transactionid", Mode: "ShareLock",
		WaitDuration: time.Duration(w) * time.Second,
	}
}

func sess(pid int, state string) client.Query {
	return client.Query{
		ResourceBase: client.ResourceBase{PID: pid, User: fmt.Sprintf("q%d", pid), State: state, BackendStart: time.Unix(1000+int64(pid), 0)},
		QueryText:    fmt.Sprintf("select %d", pid),
	}
}

// shape renders the forest as "1(2(3),4)" with a ! after duplicates and a ~
// after cycle-flagged nodes, so ordering and structure read at a glance.
func shape(forest []*blocking.Node) string {
	var f func(n *blocking.Node) string
	f = func(n *blocking.Node) string {
		s := fmt.Sprint(n.PID)
		if n.Duplicate {
			s += "!"
		}
		if n.Cycle {
			s += "~"
		}
		if len(n.Children) > 0 {
			parts := make([]string, 0, len(n.Children))
			for _, c := range n.Children {
				parts = append(parts, f(c))
			}
			s += "(" + strings.Join(parts, ",") + ")"
		}
		return s
	}
	parts := make([]string, 0, len(forest))
	for _, r := range forest {
		parts = append(parts, f(r))
	}
	return strings.Join(parts, " ")
}

func find(forest []*blocking.Node, pid int) *blocking.Node {
	var got *blocking.Node
	blocking.Walk(forest, func(n *blocking.Node, _ int) {
		if n.PID == pid && got == nil {
			got = n
		}
	})
	return got
}

var _ = Describe("BuildForest", func() {
	DescribeTable("shape",
		func(locks []client.Lock, want string) {
			Expect(shape(blocking.BuildForest(locks, nil, nil))).To(Equal(want))
		},
		Entry("no locks", nil, ""),
		Entry("one pair", []client.Lock{lk(1, 2, 5)}, "1(2)"),
		Entry("chain", []client.Lock{lk(1, 2, 5), lk(2, 3, 3)}, "1(2(3))"),
		Entry("fan-out ordered by weight then wait then PID",
			[]client.Lock{lk(1, 2, 5), lk(1, 3, 9), lk(1, 4, 9), lk(3, 5, 1)}, "1(3(5),2,4)"),
		Entry("two independent roots, heavier first",
			[]client.Lock{lk(10, 11, 1), lk(20, 21, 1), lk(21, 22, 1), lk(20, 23, 1)}, "20(21(22),23) 10(11)"),
		Entry("equal weight: longest wait, then PID",
			[]client.Lock{lk(10, 11, 1), lk(20, 21, 8), lk(30, 31, 8)}, "20(21) 30(31) 10(11)"),
		Entry("multi-blocker shows under each, expanded once",
			[]client.Lock{lk(1, 3, 5), lk(2, 3, 5), lk(3, 4, 1)}, "1(3(4)) 2(3!)"),
		Entry("duplicate edges and self edges are ignored",
			[]client.Lock{lk(1, 2, 5), lk(1, 2, 5), lk(2, 2, 1)}, "1(2)"),
		Entry("cycle behind a root is broken and flagged",
			[]client.Lock{lk(1, 2, 5), lk(2, 3, 5), lk(3, 2, 5)}, "1(2~(3(2!~)))"),
		Entry("deadlock with no outside blocker breaks at the lowest PID",
			[]client.Lock{lk(7, 8, 5), lk(8, 9, 5), lk(9, 7, 5)}, "7~(8(9(7!~)))"),
		Entry("deadlock with a tail hanging off it",
			[]client.Lock{lk(1, 2, 5), lk(2, 1, 5), lk(2, 3, 1)}, "1~(2(1!~,3))"),
	)

	It("is deterministic regardless of input order", func() {
		locks := []client.Lock{lk(1, 2, 5), lk(2, 3, 3), lk(1, 4, 5), lk(9, 4, 5), lk(5, 6, 1)}
		want := shape(blocking.BuildForest(locks, nil, nil))
		for i := 0; i < 20; i++ {
			shuffled := append([]client.Lock(nil), locks...)
			for j := range shuffled {
				k := (j*7 + i*3) % len(shuffled)
				shuffled[j], shuffled[k] = shuffled[k], shuffled[j]
			}
			Expect(shape(blocking.BuildForest(shuffled, nil, nil))).To(Equal(want))
		}
	})

	Describe("aggregates", func() {
		It("counts sessions transitively and finds the longest wait beneath", func() {
			f := blocking.BuildForest([]client.Lock{lk(1, 2, 5), lk(2, 3, 30), lk(1, 4, 7)}, nil, nil)
			Expect(f).To(HaveLen(1))
			Expect(f[0].Blocked).To(Equal(3))
			Expect(f[0].LongestWait).To(Equal(30 * time.Second))
			Expect(find(f, 2).Blocked).To(Equal(1))
			Expect(find(f, 3).Blocked).To(BeZero())
		})

		It("counts a shared waiter once and counts it for every root", func() {
			f := blocking.BuildForest([]client.Lock{lk(1, 3, 5), lk(2, 3, 5), lk(3, 4, 1)}, nil, nil)
			Expect(find(f, 1).Blocked).To(Equal(2))
			Expect(f[1].PID).To(Equal(2))
			Expect(f[1].Blocked).To(Equal(2), "killing either root still leaves the other blocking")
		})

		It("does not count a cycle member as blocking itself", func() {
			f := blocking.BuildForest([]client.Lock{lk(7, 8, 5), lk(8, 7, 9)}, nil, nil)
			Expect(f[0].Blocked).To(Equal(1))
			Expect(f[0].LongestWait).To(Equal(9 * time.Second))
		})
	})

	Describe("identity and enrichment", func() {
		It("takes identity from the queries snapshot and transaction age from transactions", func() {
			q1 := sess(1, "idle in transaction")
			q1.App = "migrator"
			txns := []client.Transaction{{ResourceBase: client.ResourceBase{PID: 1}, XactDuration: 90 * time.Second}}
			f := blocking.BuildForest([]client.Lock{lk(1, 2, 5)}, []client.Query{q1, sess(2, "active")}, txns)

			root := f[0]
			Expect(root.User).To(Equal("q1"))
			Expect(root.App).To(Equal("migrator"))
			Expect(root.BackendStart).To(Equal(q1.BackendStart))
			Expect(root.Query).To(Equal("select 1"))
			Expect(root.IdleInTransaction()).To(BeTrue())
			Expect(root.TxnAge).To(Equal(90 * time.Second))
			Expect(root.Missing).To(BeFalse())
			Expect(root.Key()).NotTo(Equal("1"), "key carries the backend start")
			Expect(f[0].Children[0].State).To(Equal("active"))
			Expect(f[0].Children[0].Link).NotTo(BeNil())
		})

		It("carries lock type, mode, relation and wait on the waiter", func() {
			l := lk(1, 2, 12)
			l.LockType, l.Mode, l.Relation = "relation", "AccessExclusiveLock", "public.accounts"
			c := blocking.BuildForest([]client.Lock{l}, nil, nil)[0].Children[0]
			Expect(c.LockType).To(Equal("relation"))
			Expect(c.Mode).To(Equal("AccessExclusiveLock"))
			Expect(c.Relation).To(Equal("public.accounts"))
			Expect(c.Wait).To(Equal(12 * time.Second))
		})

		It("falls back to the lock rows for a blocker missing from the snapshot", func() {
			l := lk(1, 2, 5)
			l.BlockingApp, l.BlockingQuery = "batch", "update t set v = 1"
			f := blocking.BuildForest([]client.Lock{l}, []client.Query{sess(2, "active")}, nil)
			Expect(f[0].Missing).To(BeTrue())
			Expect(f[0].User).To(Equal("u1"))
			Expect(f[0].App).To(Equal("batch"))
			Expect(f[0].Query).To(Equal("update t set v = 1"))
			Expect(f[0].State).To(BeEmpty())
			Expect(f[0].Children[0].Missing).To(BeFalse())
		})

		It("shows a prepared transaction (PID 0) as a root of its own", func() {
			f := blocking.BuildForest([]client.Lock{lk(0, 5, 5), lk(0, 6, 5)}, []client.Query{sess(5, "active")}, nil)
			Expect(shape(f)).To(Equal("0(5,6)"))
			Expect(f[0].Prepared).To(BeTrue())
			Expect(f[0].Missing).To(BeTrue())
			Expect(find(f, 5).Prepared).To(BeFalse())
		})

		It("keeps a reused PID with a different backend start a different session", func() {
			a, b := sess(1, "active"), sess(1, "active")
			b.BackendStart = b.BackendStart.Add(time.Hour)
			ka := blocking.BuildForest([]client.Lock{lk(1, 2, 1)}, []client.Query{a}, nil)[0].Key()
			kb := blocking.BuildForest([]client.Lock{lk(1, 2, 1)}, []client.Query{b}, nil)[0].Key()
			Expect(ka).NotTo(Equal(kb))
		})
	})

	It("does not mutate its inputs", func() {
		locks := []client.Lock{lk(2, 3, 1), lk(1, 2, 1)}
		blocking.BuildForest(locks, nil, nil)
		Expect(locks[0].BlockingPID).To(Equal(2))
	})
})
