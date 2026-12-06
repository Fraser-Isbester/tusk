package config_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// The TUI never delivers notifications, but it rewrites the config file when
// rules or the connection are edited. These specs pin that notifiers and
// per-rule notify lists survive those rewrites byte-for-byte in meaning.
var _ = Describe("notifiers in the config file", func() {
	const original = `# ops config
default_profile: prod

profiles:
  prod:
    url: "postgres://monitor@db.example.com:5432/prod?sslmode=require"
    # delivered by tuskd only
    notifiers:
      oncall:
        type: slack
        url_env: TUSK_SLACK_WEBHOOK
        on: [sent, error]
      events:
        type: webhook
        url: https://example.internal/tusk
        headers:
          Authorization: "Bearer ${TUSK_WEBHOOK_TOKEN}"
        timeout: 5s
        dedupe: 0s
    rules:
      - name: kill-idle
        resource: transaction
        when: "state == 'idle in transaction'"
        action: terminate
        notify: [oncall, events]
`
	var cfgPath string

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o750)).To(Succeed())
		Expect(os.WriteFile(cfgPath, []byte(original), 0o600)).To(Succeed())
	})

	load := func() config.Profile {
		GinkgoHelper()
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p, err := cfg.ResolveProfile("prod")
		Expect(err).NotTo(HaveOccurred())
		return p
	}

	It("loads notifiers and notify lists without error", func() {
		p := load()
		Expect(p.Notifiers).To(HaveLen(2))
		Expect(p.Notifiers["events"].Headers).To(HaveKeyWithValue("Authorization", "Bearer ${TUSK_WEBHOOK_TOKEN}"))
		Expect(*p.Notifiers["events"].Dedupe).To(BeZero())
		Expect(p.Rules[0].Notify).To(Equal([]string{"oncall", "events"}))
	})

	It("keeps the notifiers block, comments and ${VAR} references when the rule editor saves", func() {
		p := load()
		edited := p.Rules[0]
		edited.Cooldown = "5m" // an edit made in the TUI
		Expect(config.SaveProfileRules("prod", []rules.RuleConfig{edited})).To(Succeed())

		data, err := os.ReadFile(cfgPath) //nolint:gosec // test-controlled path
		Expect(err).NotTo(HaveOccurred())
		out := string(data)
		Expect(out).To(ContainSubstring("# delivered by tuskd only"))
		Expect(out).To(ContainSubstring("url_env: TUSK_SLACK_WEBHOOK"))
		Expect(out).To(ContainSubstring(`Authorization: "Bearer ${TUSK_WEBHOOK_TOKEN}"`))

		after := load()
		Expect(after.Notifiers).To(Equal(p.Notifiers))
		Expect(after.Rules[0].Cooldown).To(Equal("5m"))
		Expect(after.Rules[0].Notify).To(Equal([]string{"oncall", "events"}))
	})

	It("keeps notifiers when only the connection is saved from the setup screen", func() {
		p := load()
		Expect(config.SaveProfile("prod", config.Profile{Host: "db2.example.com", Port: 5432})).To(Succeed())

		after := load()
		Expect(after.Host).To(Equal("db2.example.com"))
		Expect(after.Notifiers).To(Equal(p.Notifiers))
		Expect(after.Rules).To(Equal(p.Rules))
	})

	It("does not require notifier env vars to be set just to load the config", func() {
		GinkgoT().Setenv("TUSK_SLACK_WEBHOOK", "")
		Expect(func() { load() }).NotTo(Panic())
	})
})
