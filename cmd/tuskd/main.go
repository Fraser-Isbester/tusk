// Command tuskd is the Tusk daemon: it continuously polls PostgreSQL and
// evaluates the rules engine without any TUI dependencies. It reuses the same
// config, database, and rules packages as the tusk TUI, so a profile's rules
// behave identically whether enforced interactively or headless.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/connect"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

func main() {
	var profileFlag string
	var intervalFlag time.Duration

	rootCmd := &cobra.Command{
		Use:   "tuskd",
		Short: "Tusk daemon — continuously monitors PostgreSQL and enforces rules",
		Long:  "A lightweight daemon that polls PostgreSQL and evaluates rules without any TUI dependencies.",
		RunE: func(_ *cobra.Command, _ []string) error {
			if intervalFlag <= 0 {
				return fmt.Errorf("interval must be positive, got %s", intervalFlag)
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}

			profile, err := cfg.ResolveProfile(profileFlag)
			if err != nil {
				return fmt.Errorf("resolving profile: %w", err)
			}

			profileName := profileFlag
			if profileName == "" {
				profileName = cfg.DefaultProfile
			}

			if len(profile.Rules) == 0 {
				return fmt.Errorf("no rules configured in profile %q", profileName)
			}

			// Establish any tunnel (e.g. kube-port-forward into a VPC) before
			// connecting; the daemon needs the same reachability as the TUI.
			dsn, closeTunnel, err := connect.Open(context.Background(), profile)
			if err != nil {
				return fmt.Errorf("establishing connection: %w", err)
			}
			defer func() { _ = closeTunnel() }()

			database, err := db.New(dsn, profile.DBOptions()...)
			if err != nil {
				return fmt.Errorf("connecting to database: %w", err)
			}
			defer database.Close()

			compiled, err := rules.BuildRules(profile.Rules, profile.Readonly)
			if err != nil {
				return fmt.Errorf("compiling rules: %w", err)
			}

			safety, err := profile.Safety()
			if err != nil {
				return fmt.Errorf("profile %q: %w", profileName, err)
			}
			engine := rules.NewEngine(compiled, database, rules.EngineOptions(safety, profile.Readonly)...)

			log.Print("tuskd: ", safety.Summary())
			if profile.Readonly {
				log.Printf("tuskd: profile %q is readonly: every rule action is a dry-run annotation, and cancel and terminate are refused by the database layer", profileName)
			}
			log.Printf("tuskd: profile=%s rules=%d interval=%s", profileName, engine.RuleCount(), intervalFlag)

			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			return runDaemon(ctx, engine, database, intervalFlag)
		},
	}

	rootCmd.Flags().StringVarP(&profileFlag, "profile", "P", "", "connection profile name from config file")
	rootCmd.Flags().DurationVarP(&intervalFlag, "interval", "i", 2*time.Second, "polling interval")

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// snapshotter fetches the live database state that the engine evaluates against.
// *db.DB satisfies it; a fake is used in tests. Keeping the daemon's evaluate
// loop behind this interface makes it testable without a real database.
type snapshotter interface {
	GetActiveQueries(ctx context.Context) ([]db.Query, error)
	GetTransactions(ctx context.Context) ([]db.Transaction, error)
	GetLocks(ctx context.Context) ([]db.Lock, error)
}

// runDaemon polls the database on interval and evaluates rules until ctx is
// canceled (the caller wires ctx to SIGINT/SIGTERM).
func runDaemon(ctx context.Context, engine *rules.Engine, source snapshotter, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	evaluate(ctx, engine, source)

	for {
		select {
		case <-ctx.Done():
			log.Println("tuskd: shutting down")
			return nil
		case <-ticker.C:
			evaluate(ctx, engine, source)
		}
	}
}

// evaluate fetches one snapshot and runs the engine against it. Fetch errors for
// a single resource are logged and that resource is skipped for the tick — a
// transient database blip should not crash the daemon.
func evaluate(ctx context.Context, engine *rules.Engine, source snapshotter) {
	var snap rules.Snapshot
	var err error
	if snap.Queries, err = source.GetActiveQueries(ctx); err != nil {
		log.Printf("tuskd: fetch queries: %v", err)
		snap.QueriesErr = err
	}
	if snap.Transactions, err = source.GetTransactions(ctx); err != nil {
		log.Printf("tuskd: fetch transactions: %v", err)
		snap.TransactionsErr = err
	}
	if snap.Locks, err = source.GetLocks(ctx); err != nil {
		log.Printf("tuskd: fetch locks: %v", err)
		snap.LocksErr = err
	}
	engine.Evaluate(ctx, snap)
}
