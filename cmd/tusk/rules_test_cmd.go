package main

// `tusk rules test` evaluates a profile's rules against live database state
// and prints what they would act on, without acting.
//
// Safety is structural: this file depends only on rules.Source (three read
// methods) and rules.Preview. It does not import internal/client, construct an
// rules.Engine, or reference any Executor, so no code path here can cancel or
// terminate a backend. A spec parses this file and fails if that changes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// defaultTestInterval is the sampling interval for --watch when the profile
// does not set refresh_interval (it matches the engine's 2s evaluation tick).
const defaultTestInterval = 2 * time.Second

// maxHumanMatches caps the rows printed per rule in human output.
const maxHumanMatches = 20

// rulesTestDeps are the seams `rules test` needs: how to reach the database
// and how to wait between samples. Tests inject fakes; main uses the real ones.
type rulesTestDeps struct {
	// open connects to the database and returns a read-only Source plus a
	// closer. dsn, when non-empty, overrides the profile's connection.
	open func(ctx context.Context, p config.Profile, dsn string) (rules.Source, func(), error)
	// wait blocks for d or until ctx is done (returning ctx.Err()).
	wait func(ctx context.Context, d time.Duration) error
	// now returns the current time (stamps the report).
	now func() time.Time
}

// --- report types (the JSON output; see README "rules test JSON output") ---

type testMatch struct {
	rules.Match
	TicksMatched int `json:"ticks_matched"`
}

type testRuleReport struct {
	Name       string            `json:"name"`
	Resource   string            `json:"resource"`
	Action     string            `json:"action"`
	Enabled    bool              `json:"enabled"`
	DryRun     bool              `json:"dry_run"`
	Cooldown   string            `json:"cooldown"`
	Status     string            `json:"status"` // ok | invalid | error
	Findings   []rules.Finding   `json:"findings"`
	Evaluated  int               `json:"evaluated"`
	MatchCount int               `json:"match_count"`
	Matches    []testMatch       `json:"matches"`
	ErrorCount int               `json:"error_count"`
	Errors     []rules.EvalError `json:"errors"`
}

type testSummary struct {
	Rules       int `json:"rules"`
	Invalid     int `json:"invalid"`
	WithErrors  int `json:"with_errors"`
	WithMatches int `json:"with_matches"`
	Matches     int `json:"matches"`
}

type testReport struct {
	OK          bool             `json:"ok"`
	Profile     string           `json:"profile"`
	Ticks       int              `json:"ticks"`
	IntervalMS  int64            `json:"interval_ms"`
	WatchMS     int64            `json:"watch_ms"`
	Interrupted bool             `json:"interrupted"`
	SampledAt   string           `json:"sampled_at"`
	Rules       []testRuleReport `json:"rules"`
	Summary     testSummary      `json:"summary"`
}

const (
	statusOK      = "ok"
	statusInvalid = "invalid"
	statusError   = "error"
)

type rulesTestOpts struct {
	profile string
	dsn     string
	names   []string
	watch   time.Duration
	format  string
}

func newRulesTestCmd(deps rulesTestDeps) *cobra.Command {
	var opts rulesTestOpts
	cmd := &cobra.Command{
		Use:   "test [connection-string]",
		Short: "Show what a profile's rules would match right now, without acting",
		Long: `Evaluate rules once against the live database and print the resources each
would act on, and with which action. Nothing is ever canceled or terminated:
the command only reads pg_stat_activity and pg_locks, and has no code path to
an action. Rules are evaluated even if disabled, so you can test before
enabling.

Rules (and the connection) come from the profile given with -P, or the default
profile. A connection string argument overrides the profile's connection but
the rules still come from the profile.

With --watch, sample at the profile's refresh_interval (default 2s) for the
given duration, de-duplicate matches by resource identity, and report how many
samples each matched.

Exit codes:
  0  the rules ran (matches are not an error)
  1  a rule failed validation or had CEL evaluation errors
  2  usage error, unknown profile or rule, no rules, or the database
     could not be reached`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usageErrorf("expected at most one connection string for %q, got %d arguments", cmd.CommandPath(), len(args))
			}
			return nil
		},
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				opts.dsn = args[0]
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runRulesTest(ctx, deps, opts, cmd.OutOrStdout(), cmd)
		},
	}
	cmd.Flags().StringVarP(&opts.profile, "profile", "P", "", "profile whose rules to test (default: the default profile)")
	cmd.Flags().StringArrayVar(&opts.names, "rule", nil, "only test the named rule (repeatable)")
	cmd.Flags().DurationVar(&opts.watch, "watch", 0, "sample for this long (e.g. 30s) instead of taking one snapshot")
	cmd.Flags().StringVar(&opts.format, "format", "human", "output format: human or json")
	return cmd
}

// ruleTracker accumulates one rule's results across samples.
type ruleTracker struct {
	rep    testRuleReport
	rule   rules.Rule
	index  map[string]int // match identity -> position in rep.Matches
	errKey map[string]bool
}

func runRulesTest(ctx context.Context, deps rulesTestDeps, opts rulesTestOpts, out io.Writer, cmd *cobra.Command) error {
	if opts.format != "human" && opts.format != "json" {
		return usageErrorf("invalid --format %q (want human or json)", opts.format)
	}
	if opts.watch < 0 {
		return usageErrorf("--watch must not be negative, got %s", opts.watch)
	}

	cfg, err := config.Load()
	if err != nil {
		return &exitError{code: exitUsage, err: fmt.Errorf("loading config: %w", err)}
	}
	profile, err := cfg.ResolveProfile(opts.profile)
	if err != nil {
		return &exitError{code: exitUsage, err: err}
	}
	profileName := opts.profile
	if profileName == "" {
		profileName = cfg.DefaultProfile
	}
	if profileName == "" {
		profileName = "default"
	}
	if len(profile.Rules) == 0 {
		return usageErrorf("profile %q has no rules (try `tusk rules init -P %s`)", profileName, profileName)
	}

	selected, err := selectRules(profile.Rules, opts.names)
	if err != nil {
		return usageErrorf("%v", err)
	}

	trackers, runnable := buildTrackers(profile, selected)

	interval := profile.RefreshInterval
	if interval <= 0 {
		interval = defaultTestInterval
	}
	report := testReport{
		Profile:    profileName,
		IntervalMS: interval.Milliseconds(),
		WatchMS:    opts.watch.Milliseconds(),
		Rules:      []testRuleReport{},
	}

	if runnable > 0 {
		src, closeFn, err := deps.open(ctx, profile, opts.dsn)
		if err != nil {
			return &exitError{code: exitUsage, err: fmt.Errorf("connecting: %w", err)}
		}
		defer closeFn()

		ticks := 1
		if opts.watch > 0 {
			ticks = int(opts.watch/interval) + 1
		}
		for i := 0; i < ticks; i++ {
			if i > 0 {
				if err := deps.wait(ctx, interval); err != nil {
					report.Interrupted = true
					break
				}
			}
			snap, err := rules.FetchSnapshot(ctx, src)
			if err != nil {
				if ctx.Err() != nil {
					report.Interrupted = true
					break
				}
				return &exitError{code: exitUsage, err: fmt.Errorf("reading database state: %w", err)}
			}
			if i == 0 {
				report.SampledAt = deps.now().UTC().Format(time.RFC3339)
			}
			report.Ticks++
			for _, t := range trackers {
				if t.rep.Status == statusInvalid {
					continue
				}
				t.record(rules.Preview(t.rule, snap))
			}
		}
	}

	report.finish(trackers)

	if opts.format == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(report); err != nil {
			return fmt.Errorf("writing report: %w", err)
		}
	} else {
		writeTestHuman(out, report)
	}
	if !report.OK {
		cmd.SilenceErrors = true
		return &exitError{code: exitFindings, err: errors.New("rules failed validation or evaluation")}
	}
	return nil
}

// selectRules returns the configs to test (all, or those named), in config
// order, each with its original index. An unknown name is an error.
func selectRules(all []rules.RuleConfig, names []string) ([]int, error) {
	if len(names) == 0 {
		idx := make([]int, len(all))
		for i := range all {
			idx[i] = i
		}
		return idx, nil
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	var idx []int
	found := make(map[string]bool, len(names))
	for i, c := range all {
		if want[c.Name] {
			idx = append(idx, i)
			found[c.Name] = true
		}
	}
	for _, n := range names {
		if !found[n] {
			avail := make([]string, 0, len(all))
			for _, c := range all {
				if c.Name != "" {
					avail = append(avail, c.Name)
				}
			}
			return nil, fmt.Errorf("unknown rule %q (available: %s)", n, strings.Join(avail, ", "))
		}
	}
	return idx, nil
}

// buildTrackers validates and compiles the selected rules. Rules with error
// findings are marked invalid and never evaluated. It returns the trackers and
// how many are runnable.
func buildTrackers(profile config.Profile, selected []int) ([]*ruleTracker, int) {
	all := profile.Rules
	// Findings are emitted in rule order and each rule's depend only on the
	// rules before it, so the findings for rule i are the growth in
	// Validate(all[:i+1]) over Validate(all[:i]).
	prefixLen := make([]int, len(all)+1)
	var findings []rules.Finding
	for i := range all {
		findings = rules.Validate(all[:i+1])
		prefixLen[i+1] = len(findings)
	}

	trackers := make([]*ruleTracker, 0, len(selected))
	runnable := 0
	for _, i := range selected {
		cfg := all[i]
		fs := []rules.Finding{}
		fs = append(fs, findings[prefixLen[i]:prefixLen[i+1]]...)

		t := &ruleTracker{
			index:  map[string]int{},
			errKey: map[string]bool{},
			rep: testRuleReport{
				Name: cfg.Name, Resource: cfg.Resource, Action: cfg.Action,
				Enabled: cfg.Enabled == nil || *cfg.Enabled,
				DryRun:  cfg.DryRun || profile.Readonly, Cooldown: cfg.Cooldown,
				Status: statusOK, Findings: fs, Matches: []testMatch{}, Errors: []rules.EvalError{},
			},
		}
		if rules.HasErrors(fs) {
			t.rep.Status = statusInvalid
		} else if built, err := rules.BuildRules([]rules.RuleConfig{cfg}, profile.Readonly); err != nil {
			// Validate and BuildRules are meant to agree; if they ever do not,
			// fail the rule rather than evaluate something uncompiled.
			t.rep.Status = statusInvalid
			t.rep.Findings = append(t.rep.Findings, rules.Finding{
				Rule: cfg.Name, Severity: rules.SeverityError, Field: "when", Message: err.Error()})
		} else {
			t.rule = built[0]
			runnable++
		}
		trackers = append(trackers, t)
	}
	return trackers, runnable
}

// record folds one sample's PreviewResult into the tracker.
func (t *ruleTracker) record(res rules.PreviewResult) {
	if res.Evaluated > t.rep.Evaluated {
		t.rep.Evaluated = res.Evaluated
	}
	for _, m := range res.Matches {
		if pos, ok := t.index[m.Identity]; ok {
			t.rep.Matches[pos].TicksMatched++
			t.rep.Matches[pos].Match = m // keep the freshest durations/query
			continue
		}
		t.index[m.Identity] = len(t.rep.Matches)
		t.rep.Matches = append(t.rep.Matches, testMatch{Match: m, TicksMatched: 1})
	}
	t.rep.ErrorCount += res.ErrorCount
	for _, e := range res.Errors {
		key := fmt.Sprintf("%d\x00%s", e.PID, e.Message)
		if t.errKey[key] || len(t.rep.Errors) >= rules.MaxPreviewErrors {
			continue
		}
		t.errKey[key] = true
		t.rep.Errors = append(t.rep.Errors, e)
	}
}

func (r *testReport) finish(trackers []*ruleTracker) {
	for _, t := range trackers {
		t.rep.MatchCount = len(t.rep.Matches)
		if t.rep.Status == statusOK && t.rep.ErrorCount > 0 {
			t.rep.Status = statusError
		}
		r.Rules = append(r.Rules, t.rep)
		r.Summary.Rules++
		switch t.rep.Status {
		case statusInvalid:
			r.Summary.Invalid++
		case statusError:
			r.Summary.WithErrors++
		}
		if t.rep.MatchCount > 0 {
			r.Summary.WithMatches++
			r.Summary.Matches += t.rep.MatchCount
		}
	}
	r.OK = r.Summary.Invalid == 0 && r.Summary.WithErrors == 0
}

// --- human output ---

func writeTestHuman(w io.Writer, r testReport) {
	mode := "1 snapshot"
	if r.WatchMS > 0 {
		mode = fmt.Sprintf("%d samples over %s at %s", r.Ticks, time.Duration(r.WatchMS)*time.Millisecond, time.Duration(r.IntervalMS)*time.Millisecond)
	}
	_, _ = fmt.Fprintf(w, "profile %q: testing %d %s against %s (read-only: no action is ever taken)\n",
		r.Profile, r.Summary.Rules, plural(r.Summary.Rules, "rule", "rules"), mode)
	if r.Interrupted {
		_, _ = fmt.Fprintf(w, "interrupted after %d %s\n", r.Ticks, plural(r.Ticks, "sample", "samples"))
	}

	for _, rr := range r.Rules {
		_, _ = fmt.Fprintf(w, "\nrule %s [%s]\n", rr.Name, rr.Resource)
		_, _ = fmt.Fprintf(w, "  action: %s\n", describeAction(rr))
		for _, f := range rr.Findings {
			if f.Severity == rules.SeverityInfo && rr.Status != statusInvalid {
				continue
			}
			lines := strings.Split(f.Message, "\n")
			_, _ = fmt.Fprintf(w, "  %-7s %s: %s\n", f.Severity, f.Field, lines[0])
			for _, l := range lines[1:] {
				_, _ = fmt.Fprintf(w, "          %s\n", l)
			}
		}
		if rr.Status == statusInvalid {
			_, _ = fmt.Fprintln(w, "  INVALID: not evaluated (fix the errors above)")
			continue
		}
		if !rr.Enabled {
			_, _ = fmt.Fprintln(w, "  disabled: the engine skips this rule until it is enabled; evaluated here anyway")
		}
		_, _ = fmt.Fprintf(w, "  %d of %d %s would match%s\n", rr.MatchCount, rr.Evaluated, resourcePlural(rr.Resource), watchSuffix(r))
		if rr.MatchCount > 0 {
			writeMatchTable(w, r, rr)
		}
		if rr.ErrorCount > 0 {
			_, _ = fmt.Fprintf(w, "  ERROR: %d CEL evaluation %s (the engine would treat these as no match):\n",
				rr.ErrorCount, plural(rr.ErrorCount, "error", "errors"))
			for _, e := range rr.Errors {
				_, _ = fmt.Fprintf(w, "    pid %d: %s\n", e.PID, firstLine(e.Message))
			}
			if rr.ErrorCount > len(rr.Errors) {
				_, _ = fmt.Fprintf(w, "    ... and %d more\n", rr.ErrorCount-len(rr.Errors))
			}
		}
	}

	verdict := "ok"
	if !r.OK {
		verdict = "FAILED"
	}
	_, _ = fmt.Fprintf(w, "\n%s: %d %s, %d with matches (%d %s), %d invalid, %d with evaluation errors\n",
		verdict, r.Summary.Rules, plural(r.Summary.Rules, "rule", "rules"), r.Summary.WithMatches,
		r.Summary.Matches, plural(r.Summary.Matches, "match", "matches"), r.Summary.Invalid, r.Summary.WithErrors)
}

func watchSuffix(r testReport) string {
	if r.WatchMS > 0 {
		return fmt.Sprintf(" (distinct, over %d %s)", r.Ticks, plural(r.Ticks, "sample", "samples"))
	}
	return ""
}

func writeMatchTable(w io.Writer, r testReport, rr testRuleReport) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	header := "PID\tUSER\tAPP\tDATABASE\tSTATE\tDURATION\t"
	if r.WatchMS > 0 {
		header += "SEEN\t"
	}
	_, _ = fmt.Fprintf(tw, "    %sQUERY\n", header)
	for i, m := range rr.Matches {
		if i == maxHumanMatches {
			break
		}
		pid := fmt.Sprint(m.PID)
		state := m.State
		if rr.Resource == string(rules.ResourceLock) {
			state = fmt.Sprintf("blocked by %d", m.BlockingPID)
		}
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t", pid, dash(m.User), dash(m.App), dash(m.Database), dash(state),
			(time.Duration(m.DurationMS) * time.Millisecond).Round(100*time.Millisecond))
		if r.WatchMS > 0 {
			row += fmt.Sprintf("%d/%d\t", m.TicksMatched, r.Ticks)
		}
		_, _ = fmt.Fprintf(tw, "    %s%s\n", row, dash(shorten(m.Query, 60)))
	}
	_ = tw.Flush()
	if rr.MatchCount > maxHumanMatches {
		_, _ = fmt.Fprintf(w, "    ... and %d more (use --format json for all)\n", rr.MatchCount-maxHumanMatches)
	}
}

// describeAction states what the engine would do for this rule's matches.
func describeAction(rr testRuleReport) string {
	var b strings.Builder
	b.WriteString(rr.Action)
	switch {
	case rr.DryRun:
		b.WriteString(", dry_run: true (recorded, never sent)")
	case rr.Action == "log":
		b.WriteString(", live (writes a log line)")
	default:
		b.WriteString(", LIVE (would signal each matched backend)")
	}
	if rr.Cooldown != "" {
		b.WriteString(", cooldown " + rr.Cooldown)
	} else {
		b.WriteString(", no cooldown")
	}
	return b.String()
}

func resourcePlural(resource string) string {
	switch resource {
	case "query":
		return "queries"
	case "transaction":
		return "transactions"
	case "lock":
		return "locks"
	}
	return resource + "s"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3]) + "..."
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
