package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/demo"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/version"
	"github.com/fraser-isbester/tusk/internal/view"
)

func main() {
	var profileFlag, configFlag string
	var readonlyFlag bool
	var refreshFlag time.Duration
	var demoFlag bool
	var demoSeed int64

	rootCmd := &cobra.Command{
		Use:     "tusk [connection-string]",
		Version: version.String(),
		Short:   "Tusk — a terminal UI for PostgreSQL administration",
		Long: "A k9s-style terminal UI for real-time PostgreSQL management.\n\n" +
			"Inside the TUI, :profile (or :ctx) switches to another configured profile and\n" +
			":db (or :database) to another database on the current server.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if demoFlag {
				if len(args) > 0 || profileFlag != "" {
					return errors.New("--demo takes no connection string or profile: it connects nowhere")
				}
				return runDemo(demoSeed, refreshFlag)
			}
			config.SetPath(configFlag)
			// Fail on a bad flag before dialing anything.
			if _, err := config.ResolveRefreshInterval(refreshFlag, 0); err != nil {
				return err
			}
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}

			// The same opener builds the first session and every one a
			// :profile or :db switch brings in.
			opener := session.Opener{Config: cfg, Refresh: refreshFlag, ForceReadonly: readonlyFlag}

			// Try to bring up a connection from args/profile. If we can't
			// (unresolved profile, unreachable DB), drop into the setup screen
			// instead of exiting — get people into the TUI ASAP.
			sess, reason, err := establish(opener, cfg, profileFlag, args)
			if err != nil {
				return err
			}
			var notice string
			if sess == nil {
				res, ok := view.RunSetup(cfg, opener, reason)
				if !ok {
					return nil // user quit setup
				}
				sess, notice = res.Session, res.Warning
			}
			// The TUI closes whichever session is current when it exits; this
			// covers the paths that never get that far. Close is idempotent.
			defer func() { _ = sess.Close() }()

			if sess.Engine() != nil {
				log.Print("tusk: ", sess.Safety.Summary())
				if sess.Readonly {
					log.Printf("tusk: profile %q is readonly: rule actions are dry-run annotations, cancel and terminate are refused", sess.Name)
				}
			}

			app := view.NewApp(sess, cfg, view.WithOpener(opener.Open), view.WithStartupNotice(notice), splashOpt())
			if err := app.Run(); err != nil {
				return fmt.Errorf("running tusk: %w", err)
			}
			return nil
		},
	}

	rootCmd.SetVersionTemplate("tusk {{.Version}}\n")
	rootCmd.Flags().StringVar(&configFlag, "config", "", "config file path (default $TUSK_CONFIG, else ~/.config/tusk/config.yaml)")
	rootCmd.Flags().BoolVar(&readonlyFlag, "readonly", false, "never cancel or terminate backends (rule actions become dry-run); implied by readonly: true in a profile")
	rootCmd.Flags().StringVarP(&profileFlag, "profile", "P", "", "connection profile name from config file")
	rootCmd.Flags().DurationVar(&refreshFlag, "refresh", 0,
		fmt.Sprintf("refresh interval, overriding the profile's refresh_interval (min %s, default %s)",
			config.MinRefreshInterval, config.DefaultRefreshInterval))

	rootCmd.AddCommand(newDoctorCmd())

	rootCmd.AddCommand(newRulesCmd())

	rootCmd.Flags().BoolVar(&demoFlag, "demo", false, "run against a simulated in-memory server: no database, no config, nothing connected")
	rootCmd.Flags().Int64Var(&demoSeed, "demo-seed", demo.DefaultSeed, "seed of the simulated server (same seed, same scenario)")

	demoCmd := &cobra.Command{
		Use:   "demo",
		Short: "Try tusk against a simulated server (same as --demo)",
		Long: "Runs the full TUI against a deterministic in-memory simulation: steady traffic, a slow\n" +
			"query, an idle-in-transaction session with a blocking chain behind it, dry-run rules\n" +
			"recording violations, a running vacuum and wobbling replication lag. Cancel and\n" +
			"terminate act on the simulation. Nothing is read from your config and nothing connects.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error { return runDemo(demoSeed, refreshFlag) },
	}
	demoCmd.Flags().Int64Var(&demoSeed, "demo-seed", demo.DefaultSeed, "seed of the simulated server")
	demoCmd.Flags().DurationVar(&refreshFlag, "refresh", 0, "refresh interval (min 500ms)")
	rootCmd.AddCommand(demoCmd)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(exitCodeFor(err))
	}
}

// runDemo runs the TUI over the simulated server. It never loads the config
// and never dials: the session's source is in memory and the App is given no
// config and an opener that refuses.
func runDemo(seed int64, refresh time.Duration) error {
	interval, err := config.ResolveRefreshInterval(refresh, 0)
	if err != nil {
		return err
	}
	sess, err := demo.NewSession(seed, interval)
	if err != nil {
		return err
	}
	defer func() { _ = sess.Close() }()
	refuse := func(context.Context, session.Spec) (*session.Session, error) {
		return nil, errors.New("demo mode does not connect anywhere")
	}
	if err := view.NewApp(sess, nil, view.WithOpener(refuse), splashOpt()).Run(); err != nil {
		return fmt.Errorf("running tusk: %w", err)
	}
	return nil
}

func splashOpt() view.Option {
	if os.Getenv("TUSK_NO_SPLASH") != "" {
		return view.WithSplash("", 0)
	}
	return view.WithSplash(version.Version, 1200*time.Millisecond)
}

// establish attempts to open and validate a connection. It returns a live
// session on success, or (nil, reason, nil) when the caller should fall back
// to the interactive setup screen — reason explains why (shown to the user).
// A profile that is invalid in itself (bad rule, interval or clipboard mode)
// is returned as an error instead: setup cannot fix it.
func establish(opener session.Opener, cfg *config.Config, profileFlag string, args []string) (*session.Session, string, error) {
	spec := session.Spec{Name: "cli", Profile: config.Profile{URL: ""}}
	if len(args) > 0 {
		spec.Profile.URL = args[0]
	} else {
		profile, err := cfg.ResolveProfile(profileFlag)
		var bad *config.InvalidProfileError
		if errors.As(err, &bad) {
			return nil, "", err
		}
		if err != nil {
			return nil, err.Error(), nil
		}
		name := profileFlag
		if name == "" {
			name = cfg.DefaultProfile
		}
		spec = session.Spec{Name: name, Profile: profile}
	}

	sess, err := opener.Open(context.Background(), spec)
	var invalid *session.InvalidProfileError
	if errors.As(err, &invalid) {
		return nil, "", err
	}
	if err != nil {
		return nil, err.Error(), nil
	}
	return sess, "", nil
}
