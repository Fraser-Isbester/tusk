package config_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// An unknown key is an error: `read_only: true` silently ignored would leave a
// profile that is meant to be read-only able to cancel and terminate sessions.
var _ = Describe("strict config decoding", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		for _, k := range []string{"DATABASE_URL", "PGHOST", "PGPORT", "PGUSER", "PGPASSWORD", "PGDATABASE", "PGSSLMODE"} {
			GinkgoT().Setenv(k, "")
		}
	})

	write := func(body string) {
		dir := filepath.Join(home, ".config", "tusk")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600)).To(Succeed())
	}

	DescribeTable("rejects a misspelled key, naming key, line and profile",
		func(body, key, line, where, hint string) {
			write(body)
			_, err := config.Load()
			Expect(err).To(HaveOccurred())
			msg := err.Error()
			Expect(msg).To(ContainSubstring(`"` + key + `"`))
			Expect(msg).To(ContainSubstring("line " + line))
			Expect(msg).To(ContainSubstring(where))
			if hint != "" {
				Expect(msg).To(ContainSubstring(`did you mean "` + hint + `"?`))
			}
		},
		Entry("read_only", "profiles:\n  prod:\n    url: postgres://x/y\n    read_only: true\n", "read_only", "4", "profiles.prod", "readonly"),
		Entry("readOnly", "profiles:\n  prod:\n    url: postgres://x/y\n    readOnly: true\n", "readOnly", "4", "profiles.prod", "readonly"),
		Entry("a typo in a rule", "profiles:\n  prod:\n    rules:\n      - name: r\n        resource: query\n        when: 'true'\n        action: log\n        dryrun: true\n", "dryrun", "8", "profiles.prod.rules[0]", "dry_run"),
		Entry("a typo in protect", "profiles:\n  prod:\n    protect:\n      superuser: true\n", "superuser", "4", "profiles.prod.protect", "superusers"),
		Entry("a typo in connect", "profiles:\n  prod:\n    connect:\n      vai: exec\n", "vai", "4", "profiles.prod.connect", "via"),
		Entry("a top-level typo", "default_profil: prod\nprofiles: {}\n", "default_profil", "1", "the config file", "default_profile"),
		Entry("nothing close", "profiles:\n  prod:\n    zzzzzzzz: 1\n", "zzzzzzzz", "3", "profiles.prod", ""),
		Entry("a typo of an extension key", "skins: nord\nprofiles: {}\n", "skins", "1", "the config file", "skin"),
		Entry("a typo of an extension key in a profile", "profiles:\n  prod:\n    alias: {pg: queries}\n", "alias", "3", "profiles.prod", "aliases"),
		Entry("a typo in a hotkey", "hotkeys:\n  q:\n    shortcut: Shift-Q\n    command: queries\n", "shortcut", "3", "hotkeys.q", "shortCut"),
		Entry("a typo in a profile's plugin", "profiles:\n  prod:\n    plugins:\n      top:\n        shortCut: Shift-T\n        scope: [queries]\n        command: top\n", "scope", "6", "profiles.prod.plugins.top", "scopes"),
	)

	It("accepts skin, aliases, hotkeys and plugins at the top level and in a profile", func() {
		write(`skin: nord
aliases:
  pg: queries
hotkeys:
  locks:
    shortCut: Shift-L
    command: locks
    description: Locks
plugins:
  top:
    shortCut: Shift-T
    description: top
    scopes: [queries]
    command: top
    args: [-p, $TUSK_PID]
    background: true
    confirm: true
    danger: false
profiles:
  local:
    host: localhost
    user: postgres
    database: postgres
    skin: dracula
    aliases:
      tx: transactions
    hotkeys:
      tx:
        shortCut: Shift-X
        command: transactions
    plugins:
      explain:
        shortCut: Shift-E
        scopes: [slow]
        command: echo
`)
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Skin).To(Equal("nord"))
		Expect(cfg.Aliases).To(Equal(map[string]string{"pg": "queries"}))
		Expect(cfg.HotKeys).To(HaveKeyWithValue("locks", config.HotKey{ShortCut: "Shift-L", Command: "locks", Description: "Locks"}))
		Expect(cfg.Plugins).To(HaveKey("top"))
		Expect(cfg.Plugins["top"].Args).To(Equal([]string{"-p", "$TUSK_PID"}))
		Expect(cfg.Plugins["top"].Background).To(BeTrue())

		p := cfg.Profiles["local"]
		Expect(p.Skin).To(Equal("dracula"))
		Expect(p.Aliases).To(Equal(map[string]string{"tx": "transactions"}))
		Expect(p.HotKeys).To(HaveKey("tx"))
		Expect(p.Plugins).To(HaveKey("explain"))
	})

	It("accepts every known profile key", func() {
		write(`default_profile: p
profiles:
  p:
    host: h
    port: 5432
    user: u
    password: pw
    database: d
    sslmode: disable
    readonly: true
    color: red
    refresh_interval: 3s
    protect: {superusers: true, replication: true, self: true, users: [a], apps: [b*]}
    max_actions_per_tick: 1
    max_actions_per_minute: 2
    connect: {via: exec, command: [echo]}
    rules:
      - {name: r, enabled: true, dry_run: true, resource: query, when: 'true', action: log, cooldown: 1m}
`)
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Profiles["p"].Readonly).To(BeTrue())
	})

	It("loads an empty file", func() {
		write("")
		_, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
	})

	It("loads every config example in the README", func() {
		readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
		Expect(err).NotTo(HaveOccurred())
		blocks := regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(string(readme), -1)
		n := 0
		for _, b := range blocks {
			if !strings.Contains(b[1], "profiles:") {
				continue
			}
			n++
			write(b[1])
			_, err := config.Load()
			Expect(err).NotTo(HaveOccurred(), b[1])
		}
		Expect(n).To(BeNumerically(">", 0))
	})

	It("loads what SaveProfile and SaveProfileRules write", func() {
		p := config.Profile{
			Host: "h", Port: 5432, User: "u", Database: "d", SSLMode: "disable", Readonly: true,
			Connect: &config.ConnectConfig{Via: "exec", Command: []string{"echo"}},
		}
		Expect(config.SaveProfile("p", p)).To(Succeed())
		Expect(config.SaveProfileRules("p", []rules.RuleConfig{
			{Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true, Cooldown: "1m"},
		})).To(Succeed())

		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		got := cfg.Profiles["p"]
		Expect(got.Readonly).To(BeTrue())
		Expect(got.Rules).To(HaveLen(1))
	})
})
