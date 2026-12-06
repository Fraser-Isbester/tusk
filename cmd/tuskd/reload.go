package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// ruleStore is the part of *rules.Engine a reload touches.
//
// UpdateRules replaces the engine's rule slice under its lock and never
// mutates a slice it has handed out, so an Evaluate already running keeps
// iterating the old rules to completion and the next tick sees the new ones.
// Violations are stored by value (rule name, expression, action name), so
// existing violations of a removed or renamed rule stay in the store until
// they expire and never reference freed rule state. Only Engine.ManualAction
// resolves a rule by name; for a vanished rule it returns "rule not found",
// and tuskd has no manual actions in any case.
type ruleStore interface {
	Rules() []rules.Rule
	UpdateRules([]rules.Rule)
}

// planApplier is the part of *notify.Dispatcher a reload touches.
type planApplier interface{ Apply(notify.Plan) }

// connSettings holds the profile fields that determine how tuskd connects. It
// is only ever compared, never logged, because it contains credentials.
type connSettings struct {
	URL      string
	Host     string
	Port     int
	User     string
	Password string
	Database string
	SSLMode  string
	Connect  *config.ConnectConfig
}

func connectionOf(p config.Profile) connSettings {
	return connSettings{
		URL: p.URL, Host: p.Host, Port: p.Port, User: p.User, Password: p.Password,
		Database: p.Database, SSLMode: p.SSLMode, Connect: p.Connect,
	}
}

// reloader re-reads the configuration and applies what can be applied to a
// running daemon. Reloads are serialized.
type reloader struct {
	load        func() (*config.Config, error)
	profile     string // resolved at startup; never re-derived from default_profile
	engine      ruleStore
	reopenAudit func() error   // nil when there is nothing to reopen
	conn        connSettings   // connection settings the daemon started with
	obs         reloadObserver // nil when metrics are off
	notifier    planApplier    // nil when notifications are not wired (tests)
	notifyEnv   notify.Env

	mu sync.Mutex
}

// Reload reopens the audit file, then recompiles the profile's rules and
// swaps them in. On any failure the running rules are left untouched. Every
// failure is logged at error level here, and also returned for callers.
func (r *reloader) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var errs []error

	// Rotation must be honored even when the new config is unusable.
	if r.reopenAudit != nil {
		if err := r.reopenAudit(); err != nil {
			slog.Error("reload: reopening audit log failed", "err", err)
			errs = append(errs, fmt.Errorf("reopening audit log: %w", err))
		}
	}

	err := r.reloadRules()
	if err != nil {
		slog.Error("reload: keeping previous rules", "err", err)
		errs = append(errs, err)
	}
	// Only the rules reload counts as a config reload; an audit reopen
	// failure is reported through the audit write error counter instead.
	if r.obs != nil {
		r.obs.ObserveReload(err, r.engine.Rules())
	}
	return errors.Join(errs...)
}

func (r *reloader) reloadRules() error {
	cfg, err := r.load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	profile, err := cfg.ResolveProfile(r.profile)
	if err != nil {
		return fmt.Errorf("resolving profile: %w", err)
	}
	if len(profile.Rules) == 0 {
		return errors.New("profile now has no rules; refusing to disarm the daemon")
	}
	compiled, err := rules.BuildRules(profile.Rules, profile.Readonly)
	if err != nil {
		return fmt.Errorf("compiling rules: %w", err)
	}

	// Build (and so validate) the notifier plan before touching anything, so a
	// bad notifier definition keeps the old rules and the old notifiers.
	var plan notify.Plan
	if r.notifier != nil {
		plan, err = notify.NewPlan(r.profile, profile.Notifiers, profile.Rules, r.notifyEnv)
		if err != nil {
			return fmt.Errorf("notifiers: %w", err)
		}
	}

	before := r.engine.Rules()
	// Routes first, then rules. Between the two calls the old rules still
	// run against the new routes: a rule that only exists in the new set has
	// no events yet, so its extra routes are never consulted, and a rule that
	// was removed or lost its notify list merely stops notifying a tick early.
	// The reverse order would let a new or renamed rule emit its first events
	// (detected, and a dry run or sent) before its routes exist, and those
	// notifications would be lost for good.
	if r.notifier != nil {
		r.notifier.Apply(plan)
	}
	r.engine.UpdateRules(compiled)

	if now := connectionOf(profile); !reflect.DeepEqual(now, r.conn) {
		slog.Warn("reload: connection settings changed; restart tuskd to apply them (rule changes were applied)")
	}

	added, removed, changed := diffRules(before, compiled)
	slog.Info("config reloaded",
		"rules_before", len(before), "rules_after", len(compiled),
		"added", strings.Join(added, ","),
		"removed", strings.Join(removed, ","),
		"changed", strings.Join(changed, ","))
	return nil
}

// diffRules reports rule names that were added, removed, or kept with a
// different definition. Results are sorted.
func diffRules(before, after []rules.Rule) (added, removed, changed []string) {
	old := make(map[string]rules.Rule, len(before))
	for _, r := range before {
		old[r.Name] = r
	}
	seen := make(map[string]bool, len(after))
	for _, n := range after {
		seen[n.Name] = true
		o, ok := old[n.Name]
		switch {
		case !ok:
			added = append(added, n.Name)
		case ruleSignature(o) != ruleSignature(n):
			changed = append(changed, n.Name)
		}
	}
	for _, o := range before {
		if !seen[o.Name] {
			removed = append(removed, o.Name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return added, removed, changed
}

func ruleSignature(r rules.Rule) string {
	return fmt.Sprintf("%s|%q|%s|%s|%t|%t", r.Resource, r.Expression, r.Action.Name(), r.Cooldown, r.DryRun, r.Enabled)
}

// resolvedProfileName is the profile tuskd runs: --profile, else the config's
// default_profile, else "default". It is fixed at startup so a reload never
// switches a running daemon to another profile's rules when default_profile
// is edited.
func resolvedProfileName(cfg *config.Config, flag string) string {
	switch {
	case flag != "":
		return flag
	case cfg.DefaultProfile != "":
		return cfg.DefaultProfile
	}
	return "default"
}

// reloadLoop calls Reload for every value received on sigs until ctx is done.
func reloadLoop(ctx context.Context, sigs <-chan os.Signal, r interface{ Reload() error }) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-sigs:
			slog.Info("received SIGHUP, reloading")
			_ = r.Reload() // failures are logged by Reload
		}
	}
}
