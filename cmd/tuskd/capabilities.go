package main

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// capabilityProber is satisfied by *db.DB.
type capabilityProber interface {
	Capabilities(ctx context.Context) (db.Capabilities, error)
}

// logCapabilities probes the role once at startup and logs what is degraded.
// It never fails startup: a probe error is logged and the daemon carries on.
func logCapabilities(ctx context.Context, p capabilityProber, rs []rules.Rule) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	caps, err := p.Capabilities(ctx)
	if err != nil {
		log.Printf("tuskd: level=warn msg=%q err=%v", "capability check failed", err)
		return
	}
	for _, line := range capabilityWarnings(caps, rs) {
		log.Print(line)
	}
}

// capabilityWarnings builds the log lines for the given capabilities: one line
// listing every problem, plus an explicit one when an enabled rule whose action
// signals a backend (rules.SignalsBackend: cancel, terminate) cannot work
// because the role may not signal other sessions. A gated action that does not
// signal (a webhook, say) needs no pg_signal_backend and is not named.
func capabilityWarnings(caps db.Capabilities, rs []rules.Rule) []string {
	problems := caps.Problems()
	if len(problems) == 0 {
		return nil
	}
	var out []string
	features := make([]string, len(problems))
	fixes := make([]string, len(problems))
	for i, p := range problems {
		features[i] = p.Feature
		fixes[i] = p.Fix
	}
	out = append(out, "tuskd: level=warn msg="+quote("degraded capabilities")+
		" user="+quote(caps.User)+
		" problems="+quote(strings.Join(features, "; "))+
		" fixes="+quote(strings.Join(fixes, " ")))

	if !caps.SignalBackend && !caps.Superuser {
		var names []string
		for _, r := range rs {
			if r.Enabled && rules.SignalsBackend(r.Action) {
				names = append(names, r.Name)
			}
		}
		if len(names) > 0 {
			out = append(out, "tuskd: level=warn msg="+quote("rules that signal backends will fail on other users' sessions: role lacks pg_signal_backend")+
				" user="+quote(caps.User)+
				" rules="+quote(strings.Join(names, ","))+
				" fix="+quote("GRANT pg_signal_backend TO "+db.QuoteIdent(caps.User)+";"))
		}
	}
	return out
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}
