package notify

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/fraser-isbester/tusk/internal/audit"
)

// SchemaVersion is the generic webhook payload version.
const SchemaVersion = 1

// webhookPayload is the audit record plus delivery context. The embedded
// Record's fields are flattened, so field names match the audit log exactly.
type webhookPayload struct {
	Schema  int    `json:"schema"`
	Profile string `json:"profile"`
	Tuskd   string `json:"tuskd"`
	audit.Record
}

// Webhook POSTs each message as one JSON object.
type Webhook struct {
	transport
	profile string
	version string
}

var _ Notifier = (*Webhook)(nil)

// Notify implements Notifier.
func (w *Webhook) Notify(ctx context.Context, m Message) error {
	body, err := json.Marshal(webhookPayload{
		Schema: SchemaVersion, Profile: w.profile, Tuskd: w.version, Record: m.Record,
	})
	if err != nil {
		return fmt.Errorf("encoding payload: %w", err) // unreachable: strings and ints only
	}
	return w.post(ctx, body)
}
