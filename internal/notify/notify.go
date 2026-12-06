// Package notify delivers violation events to operator-configured HTTP
// endpoints (generic webhooks and Slack-compatible incoming webhooks).
//
// Notifications observe enforcement; they never replace or gate it. Delivery
// runs on per-notifier worker goroutines behind bounded queues, so a slow or
// dead endpoint cannot stall the evaluation loop.
package notify

import (
	"context"
	"errors"
	"time"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// Event names accepted in a notifier's `on:` list.
const (
	EventDetected = "detected"
	EventSent     = "sent"
	EventError    = "error"
	EventClosed   = "closed"
	// EventDryRun is the action event of a dry-run rule: what would have happened.
	EventDryRun = "dry_run"
)

// DefaultOn is the event set delivered when a notifier has no `on:` list.
var DefaultOn = []string{EventSent, EventError}

var validEvents = map[string]bool{
	EventDetected: true, EventSent: true, EventError: true, EventClosed: true, EventDryRun: true,
}

// EventName classifies a violation event into a notifier event name, or ""
// when the event is never delivered (cooldown markers, and the "action
// triggered" event that precedes every executed action).
//
// This deliberately mirrors the classification behind tuskd_actions_total:
// an automatic action on a dry-run rule emits "action" and never "sent" or
// "error", so that "action" event is the dry run. Manual actions on dry-run
// rules really execute and are reported as sent/error.
func EventName(v rules.Violation, e rules.ViolationEvent) string {
	switch e.Kind {
	case rules.EventDetected:
		return EventDetected
	case rules.EventAction:
		if v.DryRun && !e.Manual {
			return EventDryRun
		}
	case rules.EventSent:
		return EventSent
	case rules.EventError:
		return EventError
	case rules.EventClosed:
		return EventClosed
	}
	return ""
}

// Message is one notification: an audit record plus the notifier event name
// that selected it.
type Message struct {
	Profile string
	Event   string
	Record  audit.Record
}

// Notifier delivers one message. Implementations must be safe for concurrent
// use. A returned error should be a *DeliveryError when the caller can tell
// whether a retry is worthwhile; any other error is treated as permanent.
type Notifier interface {
	Notify(ctx context.Context, m Message) error
}

// DeliveryError describes a failed delivery attempt. Its text must never
// contain the endpoint URL, headers or any other secret.
type DeliveryError struct {
	Err        error
	Retryable  bool
	RetryAfter time.Duration // server-requested delay, 0 if none
}

func (e *DeliveryError) Error() string { return e.Err.Error() }
func (e *DeliveryError) Unwrap() error { return e.Err }

func asDeliveryError(err error) *DeliveryError {
	var de *DeliveryError
	if errors.As(err, &de) {
		return de
	}
	return nil
}

// Clock abstracts time so retry backoff and rate limiting are testable
// without sleeping.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the wall clock.
type RealClock struct{}

// Now implements Clock.
func (RealClock) Now() time.Time { return time.Now() }

// After implements Clock.
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Notification result labels, shared with the metrics observer.
const (
	ResultDelivered  = "delivered"
	ResultFailed     = "failed"
	ResultDropped    = "dropped"
	ResultSuppressed = "suppressed"
)

// Observer receives delivery statistics. Methods must not block.
type Observer interface {
	// Added is called when a notifier is configured, so series exist at zero.
	Added(notifier string)
	Count(notifier, result string)
	QueueLength(notifier string, n int)
}
