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
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/tui"
	"github.com/fraser-isbester/tusk/internal/version"
)

func main() {
	var profileFlag, configFlag string
	var readonlyFlag bool
	var refreshFlag time.Duration

	rootCmd := &cobra.Command{
		Use:     "tusk [connection-string]",
		Version: version.String(),
		Short:   "Tusk — a terminal UI for PostgreSQL administration",
		Long: "A k9s-style terminal UI for real-time PostgreSQL management.\n\n" +
			"Inside the TUI, :profile (or :ctx) switches to another configured profile and\n" +
			":db (or :database) to another database on the current server.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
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
			if sess == nil {
				res, ok := tui.RunSetup(cfg, opener, reason)
				if !ok {
					return nil // user quit setup
				}
				sess = res.Session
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

			app := tui.NewApp(sess, cfg, tui.WithOpener(opener.Open))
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

	if err := rootCmd.Execute(); err != nil {
		os.Exit(exitCodeFor(err))
	}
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
