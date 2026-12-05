package db_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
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

// cancelPID cancels pid's running query for test cleanup. It is raw SQL on
// purpose: the db package has no bare-PID signal method, so that production
// code cannot signal a PID that was reused.
func cancelPID(d *db.DB, pid int) {
	_, _ = d.Pool().Exec(context.Background(), "SELECT pg_cancel_backend($1)", pid)
}

var _ = Describe("IsInsufficientPrivilege", func() {
	It("goes by SQLSTATE 42501, wrapped or not, and never by message text", func() {
		Expect(db.IsInsufficientPrivilege(&pgconn.PgError{Code: "42501"})).To(BeTrue())
		Expect(db.IsInsufficientPrivilege(fmt.Errorf("pg_cancel_backend for pid 1: %w", &pgconn.PgError{Code: "42501", Message: "anything"}))).To(BeTrue())
		Expect(db.IsInsufficientPrivilege(&pgconn.PgError{Code: "57014", Message: "insufficient privilege"})).To(BeFalse())
		Expect(db.IsInsufficientPrivilege(errors.New("insufficient_privilege 42501"))).To(BeFalse())
		Expect(db.IsInsufficientPrivilege(nil)).To(BeFalse())
	})
})
