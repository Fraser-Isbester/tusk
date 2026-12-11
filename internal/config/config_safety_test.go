package config_test

import (
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("Safety settings", func() {
	var cfgPath string

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o750)).To(Succeed())
	})

	write := func(body string) {
		Expect(os.WriteFile(cfgPath, []byte(body), 0o600)).To(Succeed())
	}

	safetyOf := func(name string) rules.Safety {
		GinkgoHelper()
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p, err := cfg.ResolveProfile(name)
		Expect(err).NotTo(HaveOccurred())
		s, err := p.Safety()
		Expect(err).NotTo(HaveOccurred())
		return s
	}

	const protectedProfile = `default_profile: prod
profiles:
  prod:
    host: db.example.com
    # keep superusers protected
    protect:
      superusers: true
      users: [rds_superuser_user]
      apps: ["pg_dump", "pgbackrest*"]
    max_actions_per_tick: 2
    max_actions_per_minute: 0
    rules:
      - name: old
        resource: query
        when: "true"
        action: log
`

	It("defaults to protecting superusers and replication, with caps of 5 per tick and 30 per minute", func() {
		write("profiles:\n  dev:\n    host: localhost\n")
		Expect(safetyOf("dev")).To(Equal(rules.DefaultSafety()))
	})

	It("reads the protect block and caps, where an explicit 0 means unlimited", func() {
		write(protectedProfile)
		Expect(safetyOf("prod")).To(Equal(rules.Safety{
			Superusers: true, Replication: true,
			Users: []string{"rds_superuser_user"}, Apps: []string{"pg_dump", "pgbackrest*"},
			MaxActionsPerTick: 2, MaxActionsPerMinute: 0,
		}))
	})

	It("lets a profile turn the role protections off", func() {
		write("profiles:\n  dev:\n    protect:\n      superusers: false\n      replication: false\n")
		s := safetyOf("dev")
		Expect(s.Superusers).To(BeFalse())
		Expect(s.Replication).To(BeFalse())
	})

	DescribeTable("rejects when the profile is resolved, while other profiles still load",
		func(body, msg string) {
			write(body + "  ok:\n    host: x\n")
			cfg, err := config.Load()
			Expect(err).NotTo(HaveOccurred())
			_, err = cfg.ResolveProfile("dev")
			Expect(err).To(MatchError(And(ContainSubstring(`profile "dev"`), ContainSubstring(msg))))
			_, err = cfg.ResolveProfile("ok")
			Expect(err).NotTo(HaveOccurred())
		},
		Entry("protect.self: false", "profiles:\n  dev:\n    protect:\n      self: false\n", "protect.self cannot be disabled"),
		Entry("a negative cap", "profiles:\n  dev:\n    max_actions_per_tick: -1\n", "max_actions_per_tick"),
		Entry("a glob in protect.users", "profiles:\n  dev:\n    protect:\n      users: [\"app_*\"]\n", "protect.users"),
		Entry("an empty app pattern", "profiles:\n  dev:\n    protect:\n      apps: [\"\"]\n", "protect.apps"),
	)

	It("keeps the protect block and caps, with comments, when the rule editor saves rules", func() {
		write(protectedProfile)
		Expect(config.SaveProfileRules("prod", []rules.RuleConfig{
			{Name: "new", Resource: "transaction", When: "true", Action: "cancel"},
		})).To(Succeed())

		data, err := os.ReadFile(cfgPath) //nolint:gosec // test-controlled path under a temp HOME
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(And(
			ContainSubstring("# keep superusers protected"),
			ContainSubstring("name: new"),
			Not(ContainSubstring("name: old")),
		))
		Expect(safetyOf("prod")).To(Equal(rules.Safety{
			Superusers: true, Replication: true,
			Users: []string{"rds_superuser_user"}, Apps: []string{"pg_dump", "pgbackrest*"},
			MaxActionsPerTick: 2, MaxActionsPerMinute: 0,
		}))
	})

	It("keeps them when the setup screen saves connection details", func() {
		write(strings.Replace(protectedProfile, "    max_actions_per_tick", "    readonly: true\n    max_actions_per_tick", 1))
		Expect(config.SaveProfile("prod", config.Profile{Host: "db2.example.com"})).To(Succeed())
		Expect(mustProfile("prod").Readonly).To(BeTrue())
		Expect(safetyOf("prod").Users).To(Equal([]string{"rds_superuser_user"}))
		Expect(*mustProfile("prod").MaxActionsPerTick).To(Equal(2))
	})
})

func mustProfile(name string) config.Profile {
	cfg, err := config.Load()
	Expect(err).NotTo(HaveOccurred())
	p, err := cfg.ResolveProfile(name)
	Expect(err).NotTo(HaveOccurred())
	return p
}
