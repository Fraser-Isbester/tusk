// Command tuskd is the Tusk daemon: it continuously polls PostgreSQL and
// evaluates the rules engine without any TUI dependencies. It reuses the same
// config, database, and rules packages as the tusk TUI, so a profile's rules
// behave identically whether enforced interactively or headless.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/connect"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/version"
)

func main() {
	var profileFlag, configFlag string
	var intervalFlag time.Duration
	var auditFlag, logFormatFlag, listenFlag string
	var auditRequiredFlag, readonlyFlag bool

	rootCmd := &cobra.Command{
		Use:     "tuskd",
		Version: version.String(),
		Short:   "Tusk daemon — continuously monitors PostgreSQL and enforces rules",
		Long:    "A lightweight daemon that polls PostgreSQL and evaluates rules without any TUI dependencies.",
		RunE: func(_ *cobra.Command, _ []string) error {
			if intervalFlag <= 0 {
				return fmt.Errorf("interval must be positive, got %s", intervalFlag)
			}
			if err := setupLogger(os.Stderr, logFormatFlag); err != nil {
				return err
			}
			if err := validateAuditFlags(auditRequiredFlag, auditFlag); err != nil {
				return err
			}

			// Bind before connecting to anything so a busy port fails fast.
			var opsLn net.Listener
			if listenFlag != "" {
				var err error
				if opsLn, err = listenOps(listenFlag); err != nil {
					return err
				}
				defer func() { _ = opsLn.Close() }()
			}

			config.SetPath(configFlag)
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}

			profile, err := resolveDaemonProfile(cfg, profileFlag, readonlyFlag)
			if err != nil {
				return fmt.Errorf("resolving profile: %w", err)
			}

			profileName := resolvedProfileName(cfg, profileFlag)

			if len(profile.Rules) == 0 {
				return fmt.Errorf("no rules configured in profile %q", profileName)
			}

			// Establish any tunnel (e.g. kube-port-forward into a VPC) before
			// connecting; the daemon needs the same reachability as the TUI.
			target, closeTunnel, err := connect.Open(context.Background(), profile)
			if err != nil {
				return fmt.Errorf("establishing connection: %w", err)
			}
			defer func() { _ = closeTunnel() }()

			database, err := db.New(target.DSN, append(target.Options(), profile.DBOptions()...)...)
			if err != nil {
				return fmt.Errorf("connecting to database: %w", err)
			}
			defer database.Close()

			compiled, err := rules.BuildRules(profile.Rules, profile.Readonly)
			if err != nil {
				return fmt.Errorf("compiling rules: %w", err)
			}

			// Without --audit-required a file that cannot be opened is already
			// fatal here; the flag adds the gate below, not a new open check.
			auditOut, closeAudit, reopenAudit, err := openAudit(auditFlag, os.Stdout)
			if err != nil {
				return fmt.Errorf("opening audit log: %w", err)
			}
			defer func() {
				if err := closeAudit(); err != nil {
					slog.Error("closing audit log", "err", err)
				}
			}()
			tel := newTelemetry(time.Now, intervalFlag)
			aw := wireAudit(tel, auditOut, reopenAudit, auditRequiredFlag)
			safety, err := profile.Safety()
			if err != nil {
				return fmt.Errorf("profile %q: %w", profileName, err)
			}
			engineOpts := rules.EngineOptions(safety, profile.Readonly)
			if aw.gate != nil {
				engineOpts = append(engineOpts, rules.WithActionGate(aw.gate))
			}
			engine := rules.NewEngine(compiled, database, engineOpts...)
			tel.SetRules(engine.Rules())
			tel.MarkConfigLoaded()

			buildVersion, _ := buildInfo()
			notifyEnv := notify.Env{LookupEnv: os.LookupEnv, Version: buildVersion}
			plan, err := notify.NewPlan(profileName, profile.Notifiers, profile.Rules, notifyEnv)
			if err != nil {
				return fmt.Errorf("notifiers: %w", err)
			}
			dispatcher := notify.NewDispatcher(notify.Options{Observer: tel})
			dispatcher.Apply(plan)
			// Registered after the audit close, so it runs first: queued
			// notifications get their flush window before the process exits.
			// Shutdown is idempotent; with --listen it runs earlier, below.
			defer dispatcher.Shutdown()

			engine.SetEventSink(multiSink{
				logSink{next: aw.sink},
				tel,
				dispatcher,
			})

			slog.Info("tuskd started", "version", version.String(), "profile", profileName, "rules", engine.RuleCount(), "notifiers", len(plan.Specs), "interval", intervalFlag.String())
			slog.Info("tuskd safety", "limits", safety.Summary())
			if profile.Readonly {
				slog.Info("profile is readonly: every rule action is a dry-run annotation, and cancel and terminate are refused by the database layer", "profile", profileName)
			}
			logCapabilities(context.Background(), database, engine.Rules())

			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()

			if opsLn != nil {
				slog.Info("serving metrics and health", "addr", opsLn.Addr().String())
				srv := newOpsServer(opsHandler(tel.reg.Handler(), tel.health.Ready))
				// The ops server outlives the signal context so the final
				// notification drop counts can still be scraped while the
				// dispatcher flushes. The sequence is unchanged in length: the
				// flush used to follow the ops shutdown, now it precedes it.
				opsCtx, stopOps := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() {
					defer close(done)
					if err := serveOps(opsCtx, srv, opsLn, shutdownTimeout); err != nil {
						slog.Error("ops server", "err", err)
					}
				}()
				defer func() { dispatcher.Shutdown(); stopOps(); <-done }()
			}

			// SIGHUP exists on Windows but is never delivered, so this is inert there.
			hup := make(chan os.Signal, 1)
			signal.Notify(hup, syscall.SIGHUP)
			defer signal.Stop(hup)
			rl := &reloader{
				load:          config.Load,
				profile:       profileName,
				engine:        engine,
				reopenAudit:   aw.reopen,
				conn:          connectionOf(profile),
				readonly:      profile.Readonly,
				forceReadonly: readonlyFlag,
				obs:           tel,
				notifier:      dispatcher,
				notifyEnv:     notifyEnv,
			}
			go reloadLoop(ctx, hup, rl)

			return runDaemon(ctx, engine, database, intervalFlag, tel)
		},
	}

	rootCmd.SetVersionTemplate("tuskd {{.Version}}\n")
	rootCmd.Flags().StringVar(&configFlag, "config", "", "config file path (default $TUSK_CONFIG, else ~/.config/tusk/config.yaml)")
	rootCmd.Flags().StringVarP(&profileFlag, "profile", "P", "", "connection profile name from config file")
	rootCmd.Flags().DurationVarP(&intervalFlag, "interval", "i", 2*time.Second, "polling interval")

	rootCmd.Flags().StringVar(&auditFlag, "audit-file", "-", "append JSON-lines audit events to this file (created 0600); '-' writes to stdout")
	rootCmd.Flags().BoolVar(&auditRequiredFlag, "audit-required", false, "fail closed: never send a cancel or terminate unless its intent was first written and fsynced to --audit-file (requires --audit-file)")
	rootCmd.Flags().StringVar(&listenFlag, "listen", "", "serve /metrics, /healthz and /readyz on this address, e.g. 127.0.0.1:9187 (no TLS or auth; bind to localhost or a private interface); empty disables")
	rootCmd.Flags().BoolVar(&readonlyFlag, "readonly", false, "never cancel or terminate backends (rule actions become dry-run); implied by readonly: true in the profile")
	rootCmd.Flags().StringVar(&logFormatFlag, "log-format", "text", "operational log format on stderr: text or json")

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// setupLogger installs the default slog logger writing to w.
func setupLogger(w io.Writer, format string) error {
	var h slog.Handler
	switch format {
	case "text":
		h = slog.NewTextHandler(w, nil)
	case "json":
		h = slog.NewJSONHandler(w, nil)
	default:
		return fmt.Errorf("invalid --log-format %q: want text or json", format)
	}
	slog.SetDefault(slog.New(h))
	return nil
}

// logSink forwards to the audit sink and mirrors enforcement activity to the
// operational log, so it stays visible in journald when --audit-file is set.
type logSink struct{ next rules.EventSink }

func (l logSink) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	l.next.ViolationEvent(v, e)
	attrs := []any{"rule", v.RuleName, "pid", v.Target.Backend.PID, "action", v.ActionName, "manual", e.Manual, "message", e.Message}
	switch e.Kind {
	case rules.EventError:
		slog.Warn("action failed", attrs...)
	case rules.EventSent:
		slog.Info("action executed", attrs...)
	case rules.EventSkipped:
		// The engine records one per streak of refusals, not one per tick.
		slog.Warn("action blocked", attrs...)
	}
}

// multiSink delivers each event to every sink in order.
type multiSink []rules.EventSink

func (m multiSink) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	for _, s := range m {
		s.ViolationEvent(v, e)
	}
}

// openAudit returns the audit destination, a function that flushes and closes
// it, and a function that reopens it after rotation (nil for stdout, where
// there is nothing to reopen). "-" selects stdout, which is never closed.
func openAudit(path string, stdout io.Writer) (io.Writer, func() error, func() error, error) {
	if path == "-" {
		// Hide any Sync method: fsync on a pipe or tty fails and means nothing.
		return struct{ io.Writer }{stdout}, func() error { return nil }, nil, nil
	}
	f, err := audit.OpenFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	return f, f.Close, f.Reopen, nil
}

// snapshotter is the poller's data source. *db.DB satisfies it; a fake is used
// in tests so the daemon's loop is testable without a real database.
type snapshotter = snapshot.Source

// runDaemon polls the database on interval and evaluates rules once per
// snapshot until ctx is canceled (the caller wires ctx to SIGINT/SIGTERM).
// obs, if non-nil, is told about every completed tick.
func runDaemon(ctx context.Context, engine *rules.Engine, source snapshotter, interval time.Duration, obs tickObserver) error {
	poller := snapshot.NewPoller(source, interval)
	snaps, unsubscribe := poller.Subscribe()
	defer unsubscribe()

	pollCtx, stopPoller := context.WithCancel(ctx)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		poller.Run(pollCtx)
	}()
	// Wait for the poller so no fetch is still running against a database the
	// caller is about to close.
	defer func() {
		stopPoller()
		<-pollDone
	}()

	for {
		select {
		case <-ctx.Done():
			slog.Info("tuskd shutting down")
			return nil
		case snap, ok := <-snaps:
			if !ok {
				return nil
			}
			res := evaluate(ctx, engine, snap)
			if obs != nil {
				obs.ObserveTick(res)
			}
		}
	}
}

// evaluate runs the engine against one snapshot. Fetch errors for a single
// resource are logged and that resource is skipped for the tick: a transient
// database blip should not crash the daemon.
func evaluate(ctx context.Context, engine *rules.Engine, snap snapshot.Snapshot) tickResult {
	start := time.Now()
	res := tickResult{
		QueriesErr:      snap.QueriesErr,
		TransactionsErr: snap.TransactionsErr,
		LocksErr:        snap.LocksErr,
		Queries:         len(snap.Queries),
		Transactions:    len(snap.Transactions),
		Locks:           len(snap.Locks),
	}
	if err := snap.QueriesErr; err != nil {
		slog.Error("fetch queries", "err", err)
	}
	if err := snap.TransactionsErr; err != nil {
		slog.Error("fetch transactions", "err", err)
	}
	if err := snap.LocksErr; err != nil {
		slog.Error("fetch locks", "err", err)
	}
	engine.Evaluate(ctx, snap)
	res.Duration = snap.FetchDuration + time.Since(start)
	return res
}
