package view

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
)

var _ = Describe("Connections selection", func() {
	It("returns the user of the row on screen when a filter hides rows above it", func() {
		v := NewConnectionsView(&clienttest.Fake{}, nil)
		v.model.SetRows([]client.ConnectionGroup{
			{User: "alice", App: "web", State: "active", Count: 1},
			{User: "bob", App: "batch", State: "idle", Count: 2},
			{User: "carol", App: "batch", State: "idle", Count: 3},
		})
		v.filterText = "batch"
		v.render()
		Expect(v.table.GetRowCount()).To(Equal(3)) // header, bob, carol

		v.table.Select(1, 0)
		u, ok := v.SelectedUser()
		Expect(ok).To(BeTrue())
		Expect(u).To(Equal("bob"))
		v.table.Select(2, 0)
		u, _ = v.SelectedUser()
		Expect(u).To(Equal("carol"))
	})
})
