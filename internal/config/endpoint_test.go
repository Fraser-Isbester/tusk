package config_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

const secret = "hunter2"

var _ = Describe("Profile.Endpoint", func() {
	DescribeTable("shows where, never who or with what",
		func(p config.Profile, want string) {
			Expect(p.Endpoint()).To(Equal(want))
		},
		Entry("fields", config.Profile{Host: "db.internal", Port: 6432, Database: "orders", User: "alice", Password: "hunter2"},
			"db.internal:6432/orders"),
		Entry("defaults", config.Profile{}, "localhost:5432/postgres"),
		Entry("url", config.Profile{URL: "postgres://alice:" + secret + "@db.example.com:5433/app?sslmode=require&password=x"},
			"db.example.com:5433/app"),
		Entry("keyword dsn", config.Profile{URL: "host=h1 port=5434 dbname=kw user=u password=hunter2"},
			"h1:5434/kw"),
		Entry("unix socket", config.Profile{URL: "postgres://u@/app?host=/var/run/postgresql"},
			"/var/run/postgresql/app"),
		Entry("kube tunnel", config.Profile{Database: "app", Password: "hunter2",
			Connect: &config.ConnectConfig{Via: "kube-port-forward", Target: "svc/postgres", Context: "prod"}},
			"via kube-port-forward svc/postgres /app"),
		Entry("exec tunnel", config.Profile{Database: "app",
			Connect: &config.ConnectConfig{Via: "exec", Command: []string{"cloud-sql-proxy", "--password=hunter2"}}},
			"via exec cloud-sql-proxy /app"),
		Entry("garbage url", config.Profile{URL: "postgres://u:hunter2@[::1"}, "(invalid url):0/"),
	)

	It("never contains the password", func() {
		for _, p := range []config.Profile{
			{URL: "postgres://alice:" + secret + "@h/d"},
			{URL: "host=h password=hunter2"},
			{URL: "postgres://alice:hunter2@[::1"},
			{Password: "hunter2"},
		} {
			Expect(p.Endpoint()).NotTo(ContainSubstring("hunter2"))
			Expect(p.Endpoint()).NotTo(ContainSubstring("alice"))
		}
	})
})

var _ = Describe("Config.ProfileNames", func() {
	It("is sorted and tolerates a nil config", func() {
		var nilCfg *config.Config
		Expect(nilCfg.ProfileNames()).To(BeEmpty())
		cfg := &config.Config{Profiles: map[string]config.Profile{"b": {}, "a": {}, "c": {}}}
		Expect(cfg.ProfileNames()).To(Equal([]string{"a", "b", "c"}))
	})
})
