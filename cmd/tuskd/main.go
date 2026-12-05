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
	"github.com/fraser-isbester/tusk/internal/snapshot"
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

			database, err := db.New(dsn)
			if err != nil {
				return fmt.Errorf("connecting to database: %w", err)
			}
			defer database.Close()

			compiled, err := rules.BuildRules(profile.Rules, profile.Readonly)
			if err != nil {
				return fmt.Errorf("compiling rules: %w", err)
			}

			engine := rules.NewEngine(compiled, database, 5*time.Minute, 1000)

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

// snapshotter is the poller's data source. *db.DB satisfies it; a fake is used
// in tests so the daemon's loop is testable without a real database.
type snapshotter = snapshot.Source

// runDaemon polls the database on interval and evaluates rules once per
// snapshot until ctx is canceled (the caller wires ctx to SIGINT/SIGTERM).
func runDaemon(ctx context.Context, engine *rules.Engine, source snapshotter, interval time.Duration) error {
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
			log.Println("tuskd: shutting down")
			return nil
		case snap, ok := <-snaps:
			if !ok {
				return nil
			}
			evaluate(ctx, engine, snap)
		}
	}
}

// evaluate runs the engine against one snapshot. Fetch errors for a single
// resource are logged and that resource is skipped for the tick: a transient
// database blip should not crash the daemon.
func evaluate(ctx context.Context, engine *rules.Engine, snap snapshot.Snapshot) {
	if err := snap.QueriesErr; err != nil {
		log.Printf("tuskd: fetch queries: %v", err)
	}
	if err := snap.TransactionsErr; err != nil {
		log.Printf("tuskd: fetch transactions: %v", err)
	}
	if err := snap.LocksErr; err != nil {
		log.Printf("tuskd: fetch locks: %v", err)
	}
	engine.Evaluate(ctx, snap)
}
