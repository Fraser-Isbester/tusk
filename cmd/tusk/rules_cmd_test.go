package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("tusk rules", func() {
	var cfgPath string

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		// Keep env-derived fallbacks out of the picture.
		for _, k := range []string{"DATABASE_URL", "PGHOST", "PGPORT", "PGUSER", "PGPASSWORD", "PGDATABASE"} {
			GinkgoT().Setenv(k, "")
		}
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
	})

	writeConfig := func(s string) {
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o750)).To(Succeed())
		Expect(os.WriteFile(cfgPath, []byte(s), 0o600)).To(Succeed())
	}
	readConfig := func() string {
		b, err := os.ReadFile(cfgPath) //nolint:gosec // test-controlled temp path
		Expect(err).NotTo(HaveOccurred())
		return string(b)
	}

	// run executes `tusk rules <args>` and returns stdout, stderr, exit code.
	run := func(args ...string) (string, string, int) {
		cmd := newRulesCmd()
		var out, errb bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errb)
		cmd.SetArgs(args)
		err := cmd.Execute()
		code := 0
		if err != nil {
			code = exitCodeFor(err)
		}
		return out.String(), errb.String(), code
	}

	const goodProfile = `
default_profile: dev
profiles:
  dev:
    url: postgres://localhost/db
    rules:
      - name: slow
        resource: query
        when: "duration > duration('5s')"
        action: log
        cooldown: 1m
        dry_run: true
  prod:
    url: postgres://localhost/prod
    rules:
      - name: broken
        resource: query
        when: "nope > 1"
        action: kill
`

	Describe("validate", func() {
		BeforeEach(func() { writeConfig(goodProfile) })

		It("exits 0 and prints ok for a clean profile", func() {
			out, _, code := run("validate", "-P", "dev")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring(`profile "dev": 1 rule`))
			Expect(out).To(ContainSubstring("ok: 0 errors, 0 warnings, 0 info"))
		})

		It("defaults to the default profile", func() {
			out, _, code := run("validate")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring(`profile "dev"`))
			Expect(out).NotTo(ContainSubstring("prod"))
		})

		It("exits 1 and reports findings with CEL positions for a bad profile", func() {
			out, _, code := run("validate", "-P", "prod")
			Expect(code).To(Equal(1))
			Expect(out).To(ContainSubstring("error"))
			Expect(out).To(ContainSubstring("broken (when)"))
			Expect(out).To(ContainSubstring("<input>:1:1"))
			Expect(out).To(ContainSubstring(`unknown action "kill"`))
			Expect(out).To(ContainSubstring("FAILED: 2 errors"))
		})

		It("validates every profile with --all and fails if any has errors", func() {
			out, _, code := run("validate", "--all")
			Expect(code).To(Equal(1))
			Expect(out).To(ContainSubstring(`profile "dev"`))
			Expect(out).To(ContainSubstring(`profile "prod"`))
		})

		It("exits 2 for an unknown profile", func() {
			_, errOut, code := run("validate", "-P", "nope")
			Expect(code).To(Equal(2))
			Expect(errOut).To(ContainSubstring(`profile "nope" not found`))
		})

		It("exits 2 when the config cannot be parsed", func() {
			writeConfig("profiles: [unterminated")
			_, _, code := run("validate")
			Expect(code).To(Equal(2))
		})

		It("exits 2 for usage errors", func() {
			for _, args := range [][]string{
				{"validate", "--bogus"},
				{"validate", "--format", "xml"},
				{"validate", "--all", "-P", "dev"},
				{"validate", "extra"},
			} {
				_, _, code := run(args...)
				Expect(code).To(Equal(2), strings.Join(args, " "))
			}
		})

		It("treats warnings as non-fatal unless --strict", func() {
			writeConfig(`
profiles:
  dev:
    rules:
      - name: everything
        resource: query
        when: "true"
        action: log
`)
			_, _, code := run("validate")
			Expect(code).To(Equal(0))
			out, _, code := run("validate", "--strict")
			Expect(code).To(Equal(1))
			Expect(out).To(ContainSubstring("constant true"))
		})

		It("reports disabled rules as info without failing --strict", func() {
			writeConfig(`
profiles:
  dev:
    rules:
      - name: off
        enabled: false
        resource: query
        when: "duration > duration('1s')"
        action: log
`)
			out, _, code := run("validate", "--strict")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring("info"))
			Expect(out).To(ContainSubstring("disabled"))
		})

		It("emits a stable JSON shape with --format json", func() {
			out, _, code := run("validate", "--all", "--format", "json")
			Expect(code).To(Equal(1))

			var got struct {
				OK       bool `json:"ok"`
				Strict   bool `json:"strict"`
				Profiles []struct {
					Profile  string `json:"profile"`
					Rules    int    `json:"rules"`
					Findings []struct {
						Rule     string `json:"rule"`
						Severity string `json:"severity"`
						Field    string `json:"field"`
						Message  string `json:"message"`
					} `json:"findings"`
				} `json:"profiles"`
				Summary struct {
					Errors   int `json:"errors"`
					Warnings int `json:"warnings"`
					Infos    int `json:"infos"`
				} `json:"summary"`
			}
			Expect(json.Unmarshal([]byte(out), &got)).To(Succeed())
			Expect(got.OK).To(BeFalse())
			Expect(got.Profiles).To(HaveLen(2))
			Expect(got.Profiles[0].Profile).To(Equal("dev"))
			Expect(got.Profiles[0].Findings).To(BeEmpty())
			Expect(got.Profiles[1].Profile).To(Equal("prod"))
			Expect(got.Profiles[1].Findings).To(HaveLen(2))
			Expect(got.Profiles[1].Findings[0].Severity).To(Equal("error"))
			Expect(got.Summary.Errors).To(Equal(2))

			// findings must serialize as [] not null for clean profiles
			Expect(out).To(ContainSubstring(`"findings": []`))
		})

		It("reports ok:true in JSON for a clean profile", func() {
			out, _, code := run("validate", "-P", "dev", "--format", "json")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring(`"ok": true`))
		})
	})

	Describe("init", func() {
		It("--print writes the starter YAML to stdout and does not touch the config", func() {
			out, _, code := run("init", "--print")
			Expect(code).To(Equal(0))
			Expect(out).To(HavePrefix("# Tusk starter rule pack."))
			Expect(out).To(ContainSubstring("name: idle-in-transaction-5m"))
			_, err := os.Stat(cfgPath)
			Expect(os.IsNotExist(err)).To(BeTrue())
		})

		It("adds the pack to a profile without rules, preserving comments and other profiles", func() {
			writeConfig(`# my config
default_profile: dev

profiles:
  # the dev database
  dev:
    url: postgres://localhost/db   # local
  prod:
    url: postgres://localhost/prod
    rules:
      - name: keep-me
        resource: query
        when: "true"
        action: log
`)
			out, _, code := run("init", "-P", "dev")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring(`to profile "dev"`))

			got := readConfig()
			Expect(got).To(ContainSubstring("# my config"))
			Expect(got).To(ContainSubstring("# the dev database"))
			Expect(got).To(ContainSubstring("# local"))
			Expect(got).To(ContainSubstring("name: keep-me"))
			Expect(got).To(ContainSubstring("name: idle-in-transaction-5m"))
			Expect(got).To(ContainSubstring("# Idle-in-transaction sessions pin the xmin horizon"))

			// And the result validates clean, strictly, for the edited profile.
			_, _, code = run("validate", "-P", "dev", "--strict")
			Expect(code).To(Equal(0))
		})

		It("adds the pack to a profile whose rules list is empty", func() {
			writeConfig("profiles:\n  dev:\n    url: postgres://x/y\n    rules: []\n")
			_, _, code := run("init", "-P", "dev")
			Expect(code).To(Equal(0))
			Expect(readConfig()).To(ContainSubstring("name: lock-wait-30s"))
		})

		It("refuses, unmodified, when the profile already has rules", func() {
			writeConfig(goodProfile)
			before := readConfig()
			_, errOut, code := run("init", "-P", "dev")
			Expect(code).To(Equal(1))
			Expect(errOut).To(ContainSubstring(`profile "dev" already has 1 rule`))
			Expect(errOut).To(ContainSubstring("--print"))
			Expect(readConfig()).To(Equal(before))
		})

		It("exits 2 for an unknown profile and leaves the config alone", func() {
			writeConfig(goodProfile)
			before := readConfig()
			_, _, code := run("init", "-P", "nope")
			Expect(code).To(Equal(2))
			Expect(readConfig()).To(Equal(before))
		})
	})
})
