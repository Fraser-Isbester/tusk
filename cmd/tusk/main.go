package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/connect"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/tui"
	"github.com/fraser-isbester/tusk/internal/version"
)

// session is a validated, live connection plus everything the TUI needs to
// render it. The closer tears down any tunnel and must run after db.Close.
type session struct {
	db          *db.DB
	closeTunnel func() error
	profileName string
	color       string
	refresh     time.Duration // the profile's refresh_interval; 0 when unset
	connUser    string
	readonly    bool
	confirm     bool   // ask before cancel and terminate (profile confirm_kills, default true)
	clipboard   string // the profile's raw clipboard setting; "" falls back to the top-level one
	explain     string // the profile's raw explain setting; "" falls back to the top-level one
	ruleConfigs []rules.RuleConfig
	safety      rules.Safety
}

func main() {
	var profileFlag, configFlag string
	var readonlyFlag bool
	var refreshFlag time.Duration

	rootCmd := &cobra.Command{
		Use:     "tusk [connection-string]",
		Version: version.String(),
		Short:   "Tusk — a terminal UI for PostgreSQL administration",
		Long:    "A k9s-style terminal UI for real-time PostgreSQL management.",
		Args:    cobra.MaximumNArgs(1),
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

			// Try to bring up a connection from args/profile. If we can't
			// (unresolved profile, unreachable DB), drop into the setup screen
			// instead of exiting — get people into the TUI ASAP.
			sess, reason := establish(cfg, profileFlag, args, readonlyFlag)
			if sess == nil {
				res, ok := tui.RunSetup(cfg, reason, readonlyFlag)
				if !ok {
					return nil // user quit setup
				}
				safety, err := res.Profile.Safety()
				if err != nil {
					return fmt.Errorf("profile %q: %w", res.ProfileName, err)
				}
				sess = &session{
					safety:      safety,
					db:          res.DB,
					closeTunnel: res.Closer,
					profileName: res.ProfileName,
					color:       res.Profile.Color,
					refresh:     res.Profile.RefreshInterval,
					connUser:    res.Profile.User,
					readonly:    res.Profile.Readonly,
					confirm:     res.Profile.ConfirmKillsEnabled(),
					clipboard:   res.Profile.Clipboard,
					explain:     res.Profile.Explain,
					ruleConfigs: res.Profile.Rules,
				}
			}
			defer sess.db.Close()
			defer func() { _ = sess.closeTunnel() }()

			// Query the actual connection user if the profile didn't set one.
			if sess.connUser == "" {
				var user string
				if err := sess.db.Pool().QueryRow(context.Background(), "SELECT current_user").Scan(&user); err == nil {
					sess.connUser = user
				}
			}

			var engine *rules.Engine
			if len(sess.ruleConfigs) > 0 {
				compiled, err := rules.BuildRules(sess.ruleConfigs, sess.readonly)
				if err != nil {
					return fmt.Errorf("compiling rules: %w", err)
				}
				engine = rules.NewEngine(compiled, sess.db, rules.EngineOptions(sess.safety, sess.readonly)...)
				log.Print("tusk: ", sess.safety.Summary())
				if sess.readonly {
					log.Printf("tusk: profile %q is readonly: rule actions are dry-run annotations, cancel and terminate are refused", sess.profileName)
				}
			}

			refresh, err := config.ResolveRefreshInterval(refreshFlag, sess.refresh)
			if err != nil {
				return fmt.Errorf("profile %q: %w", sess.profileName, err)
			}

			clipMode, err := config.ResolveClipboard(cfg, sess.clipboard)
			if err != nil {
				return fmt.Errorf("profile %q: %w", sess.profileName, err)
			}

			explainOn, err := config.ResolveExplain(cfg, sess.explain)
			if err != nil {
				return fmt.Errorf("profile %q: %w", sess.profileName, err)
			}

			app := tui.NewApp(sess.db, cfg, sess.profileName, sess.color, sess.connUser, sess.readonly, engine,
				tui.WithSafety(sess.safety), tui.WithConfirmKills(sess.confirm), tui.WithRefreshInterval(refresh), tui.WithClipboardMode(clipMode), tui.WithExplain(explainOn))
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
// session on success, or (nil, reason) when the caller should fall back to the
// interactive setup screen — reason explains why (shown to the user).
func establish(cfg *config.Config, profileFlag string, args []string, readonly bool) (*session, string) {
	if len(args) > 0 {
		return connectProfile(config.Profile{URL: args[0], Readonly: readonly}, "cli")
	}

	profile, err := cfg.ResolveProfile(profileFlag)
	if err != nil {
		return nil, err.Error()
	}
	name := profileFlag
	if name == "" {
		name = cfg.DefaultProfile
	}
	profile.Readonly = profile.Readonly || readonly
	return connectProfile(profile, name)
}

// connectProfile opens any tunnel, builds the pool, and validates it with a
// ping. On any failure it tears everything down and returns a reason string so
// the caller can offer setup.
func connectProfile(profile config.Profile, name string) (*session, string) {
	target, closer, err := connect.Open(context.Background(), profile)
	if err != nil {
		return nil, err.Error()
	}
	database, err := db.New(target.DSN, append(target.Options(), profile.DBOptions()...)...)
	if err != nil {
		_ = closer()
		return nil, err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := database.Pool().Ping(ctx); err != nil {
		database.Close()
		_ = closer()
		return nil, fmt.Sprintf("could not connect to %q: %s", name, err)
	}

	safety, err := profile.Safety()
	if err != nil {
		database.Close()
		_ = closer()
		return nil, fmt.Sprintf("profile %q: %s", name, err)
	}
	return &session{
		safety:      safety,
		db:          database,
		closeTunnel: closer,
		profileName: name,
		color:       profile.Color,
		refresh:     profile.RefreshInterval,
		connUser:    profile.User,
		readonly:    profile.Readonly,
		confirm:     profile.ConfirmKillsEnabled(),
		clipboard:   profile.Clipboard,
		explain:     profile.Explain,
		ruleConfigs: profile.Rules,
	}, ""
}
