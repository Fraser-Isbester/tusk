package config_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// The pool connects lazily, so none of these specs need a server.
var _ = Describe("readonly wiring", func() {
	const dsn = "postgres://nobody@127.0.0.1:1/none?connect_timeout=1"

	newDB := func(p config.Profile) *client.DB {
		GinkgoHelper()
		d, err := client.New(dsn, p.DBOptions()...)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		return d
	}

	It("builds a read-only DB from a readonly profile", func() {
		var p config.Profile
		Expect(yaml.Unmarshal([]byte("url: "+dsn+"\nreadonly: true\n"), &p)).To(Succeed())
		d := newDB(p)
		Expect(d.ReadOnly()).To(BeTrue())
		Expect(d.TerminateBackendByID(context.Background(), client.BackendTarget(client.BackendID{PID: 1, BackendStart: time.Now()}))).To(MatchError(client.ErrReadOnly))
	})

	It("builds a normal DB otherwise", func() {
		Expect(newDB(config.Profile{URL: dsn}).ReadOnly()).To(BeFalse())
	})

	It("builds a read-only engine from a readonly profile and not otherwise", func() {
		for _, readonly := range []bool{true, false} {
			p := config.Profile{Readonly: readonly}
			safety, err := p.Safety()
			Expect(err).NotTo(HaveOccurred())
			Expect(rules.NewEngine(nil, nil, rules.EngineOptions(safety, p.Readonly)...).ReadOnly()).To(Equal(readonly))
		}
	})
})
