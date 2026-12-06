package db_test

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
)

var _ = Describe("read-only DB", func() {
	// The pool connects lazily, so these specs need no server: a refused call
	// that tried to reach one would fail with a connection error instead.
	It("refuses every signaling method with ErrReadOnly before touching the server", func() {
		d, err := db.New("postgres://nobody@127.0.0.1:1/none?connect_timeout=1", db.WithReadOnly())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		Expect(d.ReadOnly()).To(BeTrue())

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		target := db.BackendTarget(db.BackendID{PID: 1, BackendStart: time.Now()})
		for name, err := range map[string]error{
			"CancelQuery":          d.CancelQuery(ctx, 1),
			"TerminateBackend":     d.TerminateBackend(ctx, 1),
			"CancelQueryByID":      d.CancelQueryByID(ctx, target),
			"TerminateBackendByID": d.TerminateBackendByID(ctx, target),
			"zero target":          d.CancelQueryByID(ctx, db.Target{}),
		} {
			Expect(errors.Is(err, db.ErrReadOnly)).To(BeTrue(), name)
		}
	})

	It("is not read-only by default", func() {
		d, err := db.New("postgres://nobody@127.0.0.1:1/none")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		Expect(d.ReadOnly()).To(BeFalse())
	})
})
