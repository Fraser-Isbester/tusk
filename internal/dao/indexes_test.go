package dao

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
)

// indexSource is the in-memory source with indexes to report. It remembers
// the context of the last GetIndexes call.
type indexSource struct {
	clienttest.Fake
	indexes []client.IndexInfo
	asked   context.Context
}

func (s *indexSource) GetIndexes(ctx context.Context) ([]client.IndexInfo, error) {
	s.asked = ctx
	return s.indexes, s.Err
}

var _ Lister[client.IndexInfo] = (*Indexes)(nil)

var _ = Describe("Indexes", func() {
	It("lists the indexes the source reports, in the source's order", func() {
		unused := client.IndexInfo{Schema: "public", Table: "orders", IndexName: "orders_unused_idx", Scans: 0, Size: 8192}
		pkey := client.IndexInfo{Schema: "public", Table: "accounts", IndexName: "accounts_pkey", Scans: 120, Size: 16384}
		src := &indexSource{indexes: []client.IndexInfo{unused, pkey}}

		rows, err := NewIndexes(src).List(context.Background())

		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]client.IndexInfo{unused, pkey}))
	})

	It("asks the source with the caller's context, so the caller's deadline bounds the query", func() {
		src := &indexSource{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		_, err := NewIndexes(src).List(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(src.asked).To(BeIdenticalTo(ctx))
	})

	It("answers a server with no indexes with no rows and no error", func() {
		rows, err := NewIndexes(&clienttest.Fake{}).List(context.Background())

		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(BeEmpty())
	})

	It("hands the source's error back as it is, with no rows", func() {
		lost := errors.New("connection lost")

		rows, err := NewIndexes(&clienttest.Fake{Err: lost}).List(context.Background())

		Expect(err).To(BeIdenticalTo(lost))
		Expect(rows).To(BeEmpty())
	})
})
