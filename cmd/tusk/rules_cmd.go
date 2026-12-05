package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// Exit codes for the `tusk rules` subcommands.
const (
	exitOK       = 0 // success; for validate: no error findings (and no warnings under --strict)
	exitFindings = 1 // validate: error findings (or warnings under --strict); init: refused, profile already has rules; test: invalid rule or CEL evaluation errors
	exitUsage    = 2 // bad flags/arguments, unknown profile or rule, config could not be loaded or written, or (test) the database was unreachable
)

// exitError carries a process exit code out of a cobra RunE. The message has
// already been printed (or is the message to print) by the time main sees it.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func usageErrorf(format string, args ...any) error {
	return &exitError{code: exitUsage, err: fmt.Errorf(format, args...)}
}

// exitCodeFor maps an error returned by Execute to a process exit code.
func exitCodeFor(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return 1
}

// newRulesCmd builds the `tusk rules` command tree against a real database.
func newRulesCmd() *cobra.Command {
	return newRulesCmdWith(productionRulesTestDeps())
}

// newRulesCmdWith builds the command tree with injected `rules test`
// dependencies. validate and init work offline (they read and write the config
// file but never connect to Postgres); test only reads database state.
func newRulesCmdWith(testDeps rulesTestDeps) *cobra.Command {
	rulesCmd := &cobra.Command{
		Use:   "rules",
		Short: "Validate, bootstrap and test rules (only `test` connects, read-only)",
		Args:  noArgs,
	}
	rulesCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &exitError{code: exitUsage, err: err}
	})
	rulesCmd.AddCommand(newRulesValidateCmd(), newRulesInitCmd(), newRulesTestCmd(testDeps))
	return rulesCmd
}

func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageErrorf("unknown argument %q for %q", args[0], cmd.CommandPath())
	}
	return nil
}

// --- validate ---

type profileReport struct {
	Profile  string          `json:"profile"`
	Rules    int             `json:"rules"`
	Findings []rules.Finding `json:"findings"`
}

type summary struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
	Infos    int `json:"infos"`
}

type validateReport struct {
	OK       bool            `json:"ok"`
	Strict   bool            `json:"strict"`
	Profiles []profileReport `json:"profiles"`
	Summary  summary         `json:"summary"`
}

func newRulesValidateCmd() *cobra.Command {
	var (
		profile string
		all     bool
		format  string
		strict  bool
	)
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Compile and lint rules without connecting to a database",
		Long: `Compile every rule with the same CEL environments the engine uses and report
problems: unknown resource or action, CEL compile/type errors, non-bool
expressions, bad cooldowns, duplicate names, and (as warnings/info) risky or
disabled rules. Validates the default profile unless -P or --all is given.

Exit codes:
  0  no errors (and no warnings when --strict is set)
  1  one or more error findings (or warnings under --strict)
  2  usage error, unknown profile, or the config could not be loaded`,
		Args:         noArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "human" && format != "json" {
				return usageErrorf("invalid --format %q (want human or json)", format)
			}
			if all && profile != "" {
				return usageErrorf("--all and -P/--profile are mutually exclusive")
			}
			cfg, err := config.Load()
			if err != nil {
				return &exitError{code: exitUsage, err: fmt.Errorf("loading config: %w", err)}
			}

			names, err := selectProfiles(cfg, profile, all)
			if err != nil {
				return &exitError{code: exitUsage, err: err}
			}

			report := validateReport{Strict: strict, Profiles: []profileReport{}}
			for _, name := range names {
				p := cfg.Profiles[name]
				findings := rules.Validate(p.Rules)
				if findings == nil {
					findings = []rules.Finding{}
				}
				report.Profiles = append(report.Profiles, profileReport{Profile: name, Rules: len(p.Rules), Findings: findings})
				for _, f := range findings {
					switch f.Severity {
					case rules.SeverityError:
						report.Summary.Errors++
					case rules.SeverityWarning:
						report.Summary.Warnings++
					case rules.SeverityInfo:
						report.Summary.Infos++
					}
				}
			}
			failed := report.Summary.Errors > 0 || (strict && report.Summary.Warnings > 0)
			report.OK = !failed

			out := cmd.OutOrStdout()
			if format == "json" {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				enc.SetEscapeHTML(false)
				if err := enc.Encode(report); err != nil {
					return fmt.Errorf("writing report: %w", err)
				}
			} else {
				writeHumanReport(out, report)
			}
			if failed {
				// Findings were already reported; exit non-zero without
				// letting cobra print an extra error line.
				cmd.SilenceErrors = true
				return &exitError{code: exitFindings, err: errors.New("validation failed")}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&profile, "profile", "P", "", "profile to validate (default: the default profile)")
	cmd.Flags().BoolVar(&all, "all", false, "validate every profile in the config")
	cmd.Flags().StringVar(&format, "format", "human", "output format: human or json")
	cmd.Flags().BoolVar(&strict, "strict", false, "treat warnings as failures")
	return cmd
}

// selectProfiles returns the profile names to validate, in a stable order.
func selectProfiles(cfg *config.Config, profile string, all bool) ([]string, error) {
	if all {
		names := make([]string, 0, len(cfg.Profiles))
		for n := range cfg.Profiles {
			names = append(names, n)
		}
		sort.Strings(names)
		return names, nil
	}
	if _, err := cfg.ResolveProfile(profile); err != nil {
		return nil, err
	}
	name := profile
	if name == "" {
		name = cfg.DefaultProfile
	}
	if name == "" {
		name = "default"
	}
	return []string{name}, nil
}

func writeHumanReport(w io.Writer, r validateReport) {
	for _, p := range r.Profiles {
		_, _ = fmt.Fprintf(w, "profile %q: %d %s\n", p.Profile, p.Rules, plural(p.Rules, "rule", "rules"))
		for _, f := range p.Findings {
			lines := strings.Split(f.Message, "\n")
			_, _ = fmt.Fprintf(w, "  %-7s %s (%s): %s\n", f.Severity, f.Rule, f.Field, lines[0])
			for _, l := range lines[1:] {
				_, _ = fmt.Fprintf(w, "      %s\n", l)
			}
		}
	}
	verdict := "ok"
	if !r.OK {
		verdict = "FAILED"
	}
	_, _ = fmt.Fprintf(w, "%s: %d %s, %d %s, %d info\n", verdict,
		r.Summary.Errors, plural(r.Summary.Errors, "error", "errors"),
		r.Summary.Warnings, plural(r.Summary.Warnings, "warning", "warnings"),
		r.Summary.Infos)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// --- init ---

func newRulesInitCmd() *cobra.Command {
	var (
		profile   string
		printOnly bool
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Add the commented starter rule pack to a profile",
		Long: `Add the starter rule pack (all rules dry_run: true) to a profile.

With --print, write the YAML to stdout and touch nothing. Otherwise append the
rules to the profile in the config file, but only if that profile has no rules
yet: existing rules are never overwritten or reordered.

Exit codes:
  0  rules added (or printed)
  1  refused: the profile already has rules
  2  usage error, unknown profile, or the config could not be read or written`,
		Args:         noArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if printOnly {
				if _, err := cmd.OutOrStdout().Write(rules.StarterYAML()); err != nil {
					return fmt.Errorf("writing rules: %w", err)
				}
				return nil
			}

			cfg, err := config.Load()
			if err != nil {
				return &exitError{code: exitUsage, err: fmt.Errorf("loading config: %w", err)}
			}
			existing, err := cfg.ResolveProfile(profile)
			if err != nil {
				return &exitError{code: exitUsage, err: err}
			}
			name := profile
			if name == "" {
				name = cfg.DefaultProfile
			}
			if name == "" {
				name = "default"
			}
			if len(existing.Rules) > 0 {
				return &exitError{code: exitFindings, err: fmt.Errorf(
					"profile %q already has %d %s; refusing to modify them. Use `tusk rules init --print` and merge the rules you want by hand",
					name, len(existing.Rules), plural(len(existing.Rules), "rule", "rules"))}
			}

			if err := config.AddProfileRulesYAML(name, rules.StarterYAML()); err != nil {
				code := exitUsage
				if errors.Is(err, config.ErrProfileHasRules) {
					code = exitFindings
				}
				return &exitError{code: code, err: err}
			}
			starter, _ := rules.StarterRules()
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added %d starter rules (all dry_run: true) to profile %q.\nNext: tusk rules validate -P %s\n", len(starter), name, name)
			return nil
		},
	}
	cmd.Flags().StringVarP(&profile, "profile", "P", "", "profile to add rules to (default: the default profile)")
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the starter rules to stdout instead of editing the config")
	return cmd
}
