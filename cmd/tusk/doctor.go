package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/session"
)

// Exit codes for `tusk doctor`.
const (
	doctorOK       = 0
	doctorDegraded = 1
	doctorFailed   = 2
)

func newDoctorCmd() *cobra.Command {
	var profileFlag, format string
	cmd := &cobra.Command{
		Use:           "doctor [connection-string]",
		Short:         "Check that the connecting role has the privileges tusk needs",
		Long:          "Connects and reports which tusk features are available to the connecting role.\nExit status: 0 fully capable, 1 degraded, 2 connection or configuration failure.",
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(cmd *cobra.Command, args []string) {
			code := runDoctor(cmd.Context(), args, profileFlag, format, cmd.OutOrStdout(), cmd.ErrOrStderr())
			if code != doctorOK {
				os.Exit(code)
			}
		},
	}
	cmd.Flags().StringVarP(&profileFlag, "profile", "P", "", "connection profile name from config file")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text or json")
	return cmd
}

func runDoctor(ctx context.Context, args []string, profileFlag, format string, stdout, stderr io.Writer) int {
	if format != "text" && format != "json" {
		_, _ = fmt.Fprintf(stderr, "tusk doctor: unknown --format %q (want text or json)\n", format)
		return doctorFailed
	}
	cfg, err := config.Load()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "tusk doctor: loading config: %v\n", err)
		return doctorFailed
	}
	// Doctor only reads: the session is opened readonly and never started.
	opener := session.Opener{Config: cfg, ForceReadonly: true}
	sess, reason, err := establish(opener, cfg, profileFlag, args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "tusk doctor: %v\n", err)
		return doctorFailed
	}
	if sess == nil {
		_, _ = fmt.Fprintf(stderr, "tusk doctor: %s\n", reason)
		return doctorFailed
	}
	defer func() { _ = sess.Close() }()

	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	caps, err := sess.Source.Capabilities(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "tusk doctor: %v\n", err)
		return doctorFailed
	}

	problems := caps.Problems()
	if format == "json" {
		if problems == nil {
			problems = []client.Problem{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(struct {
			OK           bool                `json:"ok"`
			Capabilities client.Capabilities `json:"capabilities"`
			Problems     []client.Problem    `json:"problems"`
		}{len(problems) == 0, caps, problems})
	} else {
		writeDoctorText(stdout, caps)
	}
	if len(problems) > 0 {
		return doctorDegraded
	}
	return doctorOK
}

func writeDoctorText(w io.Writer, caps client.Capabilities) {
	role := "primary"
	if caps.InRecovery {
		role = "standby (in recovery)"
	}
	_, _ = fmt.Fprintf(w, "tusk doctor: role %s, server_version_num %d, %s", client.QuoteIdent(caps.User), caps.ServerVersionNum, role)
	if caps.Superuser {
		_, _ = fmt.Fprint(w, ", superuser")
	}
	_, _ = fmt.Fprint(w, "\n\n")
	for _, c := range caps.Checks() {
		if c.OK {
			_, _ = fmt.Fprintf(w, "✓ %s\n", c.Feature)
			continue
		}
		_, _ = fmt.Fprintf(w, "✗ %s\n    impact: %s\n    fix:    %s\n", c.Feature, c.Impact, c.Fix)
	}
	if len(caps.Problems()) == 0 {
		_, _ = fmt.Fprintln(w, "\nAll features available.")
	}
}
