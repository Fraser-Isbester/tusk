package view

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/watch"
)

func activeQuery(pid int, user string) client.Query {
	return client.Query{ResourceBase: client.ResourceBase{PID: pid, User: user, State: "active"}}
}

func pids(qs []client.Query) []int {
	out := make([]int, 0, len(qs))
	for _, q := range qs {
		out = append(out, q.PID)
	}
	return out
}

var _ = Describe("Queries.update", func() {
	var v *Queries

	BeforeEach(func() {
		v = NewQueriesView(&clienttest.Fake{}, nil)
	})

	It("moves queries that disappeared into completed, marked as such", func() {
		v.update(watch.Snapshot{Queries: []client.Query{activeQuery(1, "app"), activeQuery(2, "app")}})
		Expect(v.model.History()).To(BeEmpty())

		v.update(watch.Snapshot{Queries: []client.Query{activeQuery(1, "app")}})
		Expect(v.model.History()).To(HaveLen(1))
		Expect(v.model.History()[0].PID).To(Equal(2))
		Expect(v.model.History()[0].State).To(Equal("completed"))
		Expect(pids(v.model.Rows())).To(Equal([]int{1}))
	})

	It("does not track system backends as completed", func() {
		v.update(watch.Snapshot{Queries: []client.Query{activeQuery(3, "(system)")}})
		v.update(watch.Snapshot{})
		Expect(v.model.History()).To(BeEmpty())
	})

	It("keeps only the last 20 completed entries", func() {
		var many []client.Query
		for i := 1; i <= 25; i++ {
			many = append(many, activeQuery(i, "app"))
		}
		v.update(watch.Snapshot{Queries: many})
		v.update(watch.Snapshot{})
		Expect(v.model.History()).To(HaveLen(20))
	})

	It("keeps previous data and completion state when the fetch failed", func() {
		v.update(watch.Snapshot{Queries: []client.Query{activeQuery(1, "app")}})

		v.update(watch.Snapshot{QueriesErr: errors.New("boom")})
		Expect(pids(v.model.Rows())).To(Equal([]int{1}))
		Expect(v.model.History()).To(BeEmpty(), "a failed fetch is not proof the query finished")

		v.update(watch.Snapshot{Queries: []client.Query{activeQuery(1, "app")}})
		Expect(v.model.History()).To(BeEmpty())
	})

	It("never mutates the shared snapshot slice when sorting", func() {
		shared := []client.Query{activeQuery(3, "app"), activeQuery(1, "app"), activeQuery(2, "app")}
		v.sortCol, v.sortAsc = "PID", true

		v.update(watch.Snapshot{Queries: shared})
		v.render()

		Expect(pids(v.model.Rows())).To(Equal([]int{1, 2, 3}), "the view sorts its own copy")
		Expect(pids(shared)).To(Equal([]int{3, 1, 2}), "the snapshot other consumers read is untouched")
	})
})
