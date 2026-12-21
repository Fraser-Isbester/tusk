package config_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("Extensions", func() {
	It("unmarshals YAML extensions and validates a complete config", func() {
		raw := `
skin: dracula
aliases:
  q: queries
  bl: blocking
hotkeys:
  shift-1:
    shortCut: Shift-1
    command: queries
    description: Jump to queries
  shift-2:
    shortCut: Shift-2
    command: blocking
    description: Jump to blocking
plugins:
  pg-stat:
    shortCut: Ctrl-P
    description: Inspect PID externally
    scopes:
      - queries
      - sessions
    command: /usr/local/bin/inspect-pid
    args:
      - "--pid"
      - "$TUSK_PID"
    background: false
    confirm: true
    danger: true
`
		var ext config.Extensions
		Expect(yaml.Unmarshal([]byte(raw), &ext)).To(Succeed())
		Expect(ext.Skin).To(Equal("dracula"))
		Expect(ext.Aliases).To(Equal(map[string]string{"q": "queries", "bl": "blocking"}))
		Expect(ext.HotKeys).To(HaveLen(2))
		Expect(ext.Plugins).To(HaveKey("pg-stat"))
		Expect(ext.Plugins["pg-stat"].Confirm).To(BeTrue())
		Expect(ext.Plugins["pg-stat"].Danger).To(BeTrue())
		Expect(config.ValidateExtensions(ext)).To(Succeed())
	})

	Describe("ValidateExtensions", func() {
		It("rejects empty or whitespace alias names and empty targets", func() {
			Expect(config.ValidateExtensions(config.Extensions{
				Aliases: map[string]string{"": "queries"},
			})).To(MatchError(ContainSubstring("alias name")))

			Expect(config.ValidateExtensions(config.Extensions{
				Aliases: map[string]string{"bad alias": "queries"},
			})).To(MatchError(ContainSubstring("whitespace")))

			Expect(config.ValidateExtensions(config.Extensions{
				Aliases: map[string]string{"q": "   "},
			})).To(MatchError(ContainSubstring("target command")))
		})

		It("rejects hotkeys with missing fields or duplicate shortcuts", func() {
			Expect(config.ValidateExtensions(config.Extensions{
				HotKeys: map[string]config.HotKey{
					"a": {Command: "queries"},
				},
			})).To(MatchError(ContainSubstring("shortCut")))

			Expect(config.ValidateExtensions(config.Extensions{
				HotKeys: map[string]config.HotKey{
					"a": {ShortCut: "Shift-1"},
				},
			})).To(MatchError(ContainSubstring("command")))

			Expect(config.ValidateExtensions(config.Extensions{
				HotKeys: map[string]config.HotKey{
					"a": {ShortCut: "Shift-1", Command: "queries"},
					"b": {ShortCut: "shift-1", Command: "locks"},
				},
			})).To(MatchError(ContainSubstring("duplicate shortCut")))
		})

		It("rejects plugins with missing fields or duplicate shortcut in same scope", func() {
			Expect(config.ValidateExtensions(config.Extensions{
				Plugins: map[string]config.Plugin{
					"p": {Command: "echo", Scopes: []string{"queries"}},
				},
			})).To(MatchError(ContainSubstring("shortCut")))

			Expect(config.ValidateExtensions(config.Extensions{
				Plugins: map[string]config.Plugin{
					"p": {ShortCut: "Ctrl-X", Scopes: []string{"queries"}},
				},
			})).To(MatchError(ContainSubstring("command")))

			Expect(config.ValidateExtensions(config.Extensions{
				Plugins: map[string]config.Plugin{
					"p": {ShortCut: "Ctrl-X", Command: "echo"},
				},
			})).To(MatchError(ContainSubstring("at least one scope")))

			Expect(config.ValidateExtensions(config.Extensions{
				Plugins: map[string]config.Plugin{
					"p1": {ShortCut: "Ctrl-X", Command: "echo", Scopes: []string{"queries"}},
					"p2": {ShortCut: "ctrl-x", Command: "true", Scopes: []string{"QUERIES"}},
				},
			})).To(MatchError(ContainSubstring("duplicate shortCut")))
		})

		It("allows the same plugin shortcut in different scopes", func() {
			Expect(config.ValidateExtensions(config.Extensions{
				Plugins: map[string]config.Plugin{
					"p1": {ShortCut: "Ctrl-X", Command: "echo", Scopes: []string{"queries"}},
					"p2": {ShortCut: "Ctrl-X", Command: "true", Scopes: []string{"tables"}},
				},
			})).To(Succeed())
		})
	})

	Describe("PluginEnv", func() {
		It("exports allowlisted row fields sorted and never leaks credentials or DSNs", func() {
			env := config.PluginEnv(map[string]string{
				"pid":        "4242",
				"query_id":   "987654321",
				"database":   "prod",
				"user":       "readonly",
				"table":      "orders",
				"password":   "super-secret",
				"dsn":        "postgres://user:pass@host/db", //nolint:gosec // G101: test fixture
				"url":        "postgres://user:pass@host/db", //nolint:gosec // G101: test fixture
				"pgpassword": "nope",
				"token":      "secret-token",
				"unknown":    "ignored",
				"schema":     "",
			})

			Expect(env).To(Equal([]string{
				"TUSK_DATABASE=prod",
				"TUSK_PID=4242",
				"TUSK_QUERY_ID=987654321",
				"TUSK_TABLE=orders",
				"TUSK_USER=readonly",
			}))
		})

		It("returns nil for empty or all-filtered input", func() {
			Expect(config.PluginEnv(nil)).To(BeNil())
			Expect(config.PluginEnv(map[string]string{"password": "secret"})).To(BeNil())
		})
	})
})
