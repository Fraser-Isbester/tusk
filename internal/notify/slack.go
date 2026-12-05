package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const maxSlackQueryRunes = 200

// Slack posts a one-line summary to a Slack-compatible incoming webhook.
type Slack struct {
	transport
	profile string
}

var _ Notifier = (*Slack)(nil)

// Notify implements Notifier.
func (s *Slack) Notify(ctx context.Context, m Message) error {
	body, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: SlackText(m)})
	if err != nil {
		return fmt.Errorf("encoding payload: %w", err) // unreachable
	}
	return s.post(ctx, body)
}

// slackEscape neutralizes the three characters Slack treats as control
// characters, so user-controlled text (query, application name) cannot
// produce mentions (<!channel>) or links (<https://evil|click>).
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// SlackText renders the one-line mrkdwn summary of m.
func SlackText(m Message) string {
	r := m.Record
	var what string
	switch m.Event {
	case EventDetected:
		what = "violation detected"
	case EventDryRun:
		what = fmt.Sprintf("dry run, would %s", r.Action)
	case EventSent:
		what = fmt.Sprintf("%s executed", r.Action)
	case EventError:
		what = fmt.Sprintf("%s FAILED", r.Action)
	case EventClosed:
		what = "violation closed"
	default:
		what = m.Event
	}

	var b strings.Builder
	fmt.Fprintf(&b, "*tuskd* rule `%s`: %s", slackCode(r.Rule), slackInline(what))
	if m.Profile != "" {
		fmt.Fprintf(&b, " [%s]", slackInline(m.Profile))
	}
	fmt.Fprintf(&b, " (pid %d", r.PID)
	for _, f := range []struct{ k, v string }{{"user", r.User}, {"app", r.App}, {"db", r.Database}} {
		if f.v != "" {
			fmt.Fprintf(&b, ", %s %s", f.k, slackInline(f.v))
		}
	}
	b.WriteString(")")
	if m.Event == EventError && r.Message != "" {
		fmt.Fprintf(&b, ": %s", slackInline(r.Message))
	}
	if r.Query != "" {
		fmt.Fprintf(&b, " `%s`", slackCode(truncateRunes(oneLine(r.Query), maxSlackQueryRunes)))
	}
	return b.String()
}

// slackInline renders user-controlled text outside a code span on one line,
// escaped, with backticks neutralized so it cannot open a code span.
func slackInline(s string) string { return slackCode(oneLine(s)) }

// slackCode escapes s for use inside a code span; a backtick would end it.
func slackCode(s string) string {
	return slackEscape.Replace(strings.ReplaceAll(s, "`", "'"))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
