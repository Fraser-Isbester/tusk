package client_test

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ = Describe("New", func() {
	It("does not echo the connection string, or its password, in parse errors", func() {
		for _, dsn := range []string{
			"postgres://user:hunter2@%zz/db",
			"postgres://user:hunter2@host:notaport/db",
			"host=h password=hunter2 port=notaport",
		} {
			_, err := client.New(dsn)
			Expect(err).To(MatchError(ContainSubstring("parsing connection string")), dsn)
			Expect(err.Error()).NotTo(ContainSubstring("hunter2"), dsn)
		}
	})

	Describe("WithPasswordSource", func() {
		// Nothing listens on port 1; the source runs before the dial, so a
		// failing source is observable without a database.
		It("asks the source before every dial and reports its error", func() {
			calls := 0
			d, err := client.New("postgres://u@127.0.0.1:1/x?sslmode=disable&connect_timeout=1",
				client.WithPasswordSource(func(context.Context) (string, error) {
					calls++
					return "", errors.New("token service unavailable")
				}))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(d.Close)

			for i := 1; i <= 2; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err = d.Pool().Ping(ctx)
				cancel()
				Expect(err).To(MatchError(ContainSubstring("obtaining password: token service unavailable")))
				Expect(calls).To(Equal(i))
			}
		})

		It("ignores a nil source", func() {
			d, err := client.New("postgres://u@127.0.0.1:1/x?sslmode=disable", client.WithPasswordSource(nil))
			Expect(err).NotTo(HaveOccurred())
			d.Close()
		})
	})
})
