package views

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/db/dbtest"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

func activeQuery(pid int, user string) db.Query {
	return db.Query{ResourceBase: db.ResourceBase{PID: pid, User: user, State: "active"}}
}

func pids(qs []db.Query) []int {
	out := make([]int, 0, len(qs))
	for _, q := range qs {
		out = append(out, q.PID)
	}
	return out
}

var _ = Describe("Queries.update", func() {
	var v *Queries

	BeforeEach(func() {
		v = NewQueriesView(&dbtest.Fake{}, nil)
	})

	It("moves queries that disappeared into completed, marked as such", func() {
		v.update(snapshot.Snapshot{Queries: []db.Query{activeQuery(1, "app"), activeQuery(2, "app")}})
		Expect(v.completed).To(BeEmpty())

		v.update(snapshot.Snapshot{Queries: []db.Query{activeQuery(1, "app")}})
		Expect(v.completed).To(HaveLen(1))
		Expect(v.completed[0].PID).To(Equal(2))
		Expect(v.completed[0].State).To(Equal("completed"))
		Expect(pids(v.queries)).To(Equal([]int{1}))
	})

	It("does not track system backends as completed", func() {
		v.update(snapshot.Snapshot{Queries: []db.Query{activeQuery(3, "(system)")}})
		v.update(snapshot.Snapshot{})
		Expect(v.completed).To(BeEmpty())
	})

	It("keeps only the last 20 completed entries", func() {
		var many []db.Query
		for i := 1; i <= 25; i++ {
			many = append(many, activeQuery(i, "app"))
		}
		v.update(snapshot.Snapshot{Queries: many})
		v.update(snapshot.Snapshot{})
		Expect(v.completed).To(HaveLen(20))
	})

	It("keeps previous data and completion state when the fetch failed", func() {
		v.update(snapshot.Snapshot{Queries: []db.Query{activeQuery(1, "app")}})

		v.update(snapshot.Snapshot{QueriesErr: errors.New("boom")})
		Expect(pids(v.queries)).To(Equal([]int{1}))
		Expect(v.completed).To(BeEmpty(), "a failed fetch is not proof the query finished")

		v.update(snapshot.Snapshot{Queries: []db.Query{activeQuery(1, "app")}})
		Expect(v.completed).To(BeEmpty())
	})

	It("never mutates the shared snapshot slice when sorting", func() {
		shared := []db.Query{activeQuery(3, "app"), activeQuery(1, "app"), activeQuery(2, "app")}
		v.sortCol, v.sortAsc = "PID", true

		v.update(snapshot.Snapshot{Queries: shared})
		v.render()

		Expect(pids(v.queries)).To(Equal([]int{1, 2, 3}), "the view sorts its own copy")
		Expect(pids(shared)).To(Equal([]int{3, 1, 2}), "the snapshot other consumers read is untouched")
	})
})
