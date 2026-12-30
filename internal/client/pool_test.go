package client_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

var _ = Describe("Own backend tracking", Label("integration"), func() {
	It("forgets a connection whose setup failed, since the pool never reports its close", func() {
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		ctx := context.Background()
		database, err := client.New(dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)

		conn, err := pgtest.Client(ctx, dsn, "own_pid_test")
		Expect(err).NotTo(HaveOccurred())
		pid := int(conn.PgConn().PID())
		Expect(conn.Close(ctx)).To(Succeed()) // the setup statement now fails

		Expect(database.AfterConnect(ctx, conn)).NotTo(Succeed())
		Expect(database.OwnBackend(pid)).To(BeFalse())
	})
})
