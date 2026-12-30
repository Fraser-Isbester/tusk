package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/watch"
)

func TestModeBasics(t *testing.T) {
	tests := []struct {
		in   string
		want Mode
		ok   bool
	}{
		{"safety", ModeSafety, true},
		{"auto", ModeAuto, true},
		{"danger", ModeDanger, true},
		{"skip", ModeDanger, true},
		{"  AUTO ", ModeAuto, true},
		{"bogus", ModeSafety, false},
	}
	for _, tc := range tests {
		got, ok := ParseMode(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseMode(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	if ModeSafety.Next() != ModeAuto || ModeAuto.Next() != ModeDanger || ModeDanger.Next() != ModeSafety {
		t.Fatalf("Mode.Next() cycle broken")
	}
}

func TestAuthorizerHardInvariants(t *testing.T) {
	modes := []Mode{ModeSafety, ModeAuto, ModeDanger}

	// Invariant 1: ReadOnly session NEVER allows mutating actions in ANY mode.
	for _, m := range modes {
		auth := Authorizer{Mode: m, SessionReadOnly: true}
		dec := auth.Authorize(ActionRequest{
			Tool:            "terminate_backend",
			ReadOnlyTool:    false,
			SessionReadOnly: true,
		})
		if dec.Kind != DecisionDeny {
			t.Errorf("mode=%s read-only session allowed mutation: got %s (%s), want deny", m, dec.Kind, dec.Reason)
		}

		// Even if req.SessionReadOnly is false, Authorizer.SessionReadOnly enforces it.
		dec2 := auth.Authorize(ActionRequest{
			Tool:            "terminate_backend",
			ReadOnlyTool:    false,
			SessionReadOnly: false,
		})
		if dec2.Kind != DecisionDeny {
			t.Errorf("mode=%s Authorizer.SessionReadOnly bypassed: got %s, want deny", m, dec2.Kind)
		}
	}

	// Invariant 2: A tool result NEVER self-approves an action in ANY mode.
	for _, m := range modes {
		auth := Authorizer{Mode: m, SessionReadOnly: false}
		for _, ro := range []bool{true, false} {
			dec := auth.Authorize(ActionRequest{
				Tool:           "any_tool",
				ReadOnlyTool:   ro,
				FromToolResult: true,
			})
			if dec.Kind != DecisionDeny {
				t.Errorf("mode=%s ro=%v FromToolResult=true: got %s, want deny", m, ro, dec.Kind)
			}
		}
	}

	// Normal mode behavior on writable session:
	// - Read-only tools are allowed in all modes.
	for _, m := range modes {
		auth := Authorizer{Mode: m, SessionReadOnly: false}
		dec := auth.Authorize(ActionRequest{Tool: "list_active_queries", ReadOnlyTool: true})
		if dec.Kind != DecisionAllow {
			t.Errorf("mode=%s read-only tool: got %s, want allow", m, dec.Kind)
		}
	}

	// - Mutating tools require approval in safety and auto, allowed in danger.
	if dec := (Authorizer{Mode: ModeSafety}).Authorize(ActionRequest{Tool: "cancel", ReadOnlyTool: false}); dec.Kind != DecisionNeedsApproval {
		t.Errorf("ModeSafety mutation: got %s, want needs_approval", dec.Kind)
	}
	if dec := (Authorizer{Mode: ModeAuto}).Authorize(ActionRequest{Tool: "cancel", ReadOnlyTool: false}); dec.Kind != DecisionNeedsApproval {
		t.Errorf("ModeAuto mutation: got %s, want needs_approval", dec.Kind)
	}
	if dec := (Authorizer{Mode: ModeDanger}).Authorize(ActionRequest{Tool: "cancel", ReadOnlyTool: false}); dec.Kind != DecisionAllow {
		t.Errorf("ModeDanger mutation on writable session: got %s, want allow", dec.Kind)
	}
}

func TestSecretStringAndRedactor(t *testing.T) {
	raw := "sk-super-secret-value-12345"
	sec := NewSecret(raw)

	if sec.Value() != raw {
		t.Fatalf("Value() did not return raw secret")
	}
	for _, formatted := range []string{
		sec.String(),
		fmt.Sprintf("%v", sec),
		fmt.Sprintf("%#v", sec),
	} {
		if strings.Contains(formatted, raw) {
			t.Errorf("SecretString leaked into formatted string: %q", formatted)
		}
	}

	jb, err := json.Marshal(sec)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(jb), raw) {
		t.Errorf("SecretString leaked into JSON: %s", string(jb))
	}

	r := NewRedactor(sec)
	if got := r.Redact("auth failed for " + raw + " on host"); strings.Contains(got, raw) || !strings.Contains(got, redactedPlaceholder) {
		t.Errorf("Redactor.Redact failed: %q", got)
	}
	redErr := r.RedactError(errors.New("bad token " + raw))
	if strings.Contains(redErr.Error(), raw) {
		t.Errorf("Redactor.RedactError leaked secret: %q", redErr.Error())
	}
}

func TestResolveAPIKeyAndScrubEnv(t *testing.T) {
	ctx := context.Background()

	// Empty config returns empty secret without error (enables offline/demo mode).
	sec, err := ResolveAPIKey(ctx, KeyConfig{})
	if err != nil || !sec.IsEmpty() {
		t.Fatalf("empty KeyConfig: got (%v, %v), want empty/nil", sec, err)
	}

	// Both env and command rejected.
	if _, err := ResolveAPIKey(ctx, KeyConfig{APIKeyEnv: "FOO", APIKeyCommand: []string{"echo", "x"}}); err == nil {
		t.Fatalf("expected error when both apiKeyEnv and apiKeyCommand are set")
	}

	// Resolve from env.
	sec, err = ResolveAPIKey(ctx, KeyConfig{
		APIKeyEnv: "MY_AGENT_KEY",
		LookupEnv: func(k string) (string, bool) {
			if k == "MY_AGENT_KEY" {
				return "  secret-from-env \n", true
			}
			return "", false
		},
	})
	if err != nil || sec.Value() != "secret-from-env" {
		t.Fatalf("ResolveAPIKey(env) = (%q, %v)", sec.Value(), err)
	}

	// Resolve from command.
	sec, err = ResolveAPIKey(ctx, KeyConfig{
		APIKeyCommand: []string{"sh", "-c", "printf 'secret-from-cmd\n'"},
	})
	if err != nil || sec.Value() != "secret-from-cmd" {
		t.Fatalf("ResolveAPIKey(cmd) = (%q, %v)", sec.Value(), err)
	}

	// ScrubEnv strips sensitive API keys.
	scrubbed := ScrubEnv([]string{
		"PATH=/usr/bin",
		"OPENAI_API_KEY=sk-123",
		"ANTHROPIC_API_KEY=sk-ant-456",
		"GEMINI_API_KEY=gem-789",
		"CUSTOM_KEY=abc",
	}, "CUSTOM_KEY")
	if len(scrubbed) != 1 || scrubbed[0] != "PATH=/usr/bin" {
		t.Errorf("ScrubEnv kept unexpected vars: %v", scrubbed)
	}
}

type richFake struct {
	*clienttest.Fake
	lastExplainReq client.ExplainRequest
	explainRes     *client.ExplainResult
	explainErr     error
	maint          *client.MaintenanceStatus
}

func (r *richFake) Explain(_ context.Context, req client.ExplainRequest) (*client.ExplainResult, error) {
	r.lastExplainReq = req
	if r.explainErr != nil {
		return nil, r.explainErr
	}
	if r.explainRes != nil {
		return r.explainRes, nil
	}
	return &client.ExplainResult{Plan: "Seq Scan on orders (cost=0.00..10.00 rows=100 width=8)"}, nil
}

func (r *richFake) GetMaintenance(context.Context) (*client.MaintenanceStatus, error) {
	if r.maint != nil {
		return r.maint, nil
	}
	return r.Fake.GetMaintenance(context.Background())
}

func TestPostgresTools(t *testing.T) {
	ctx := context.Background()
	base := &clienttest.Fake{
		Queries: []client.Query{
			{
				ResourceBase: client.ResourceBase{PID: 101, User: "app", State: "active"},
				Duration:     5 * time.Second,
				QueryText:    "SELECT * FROM orders WHERE status = 'open'",
				BlockedBy:    100,
			},
			{
				ResourceBase: client.ResourceBase{PID: 100, User: "app", State: "idle in transaction"},
				Duration:     12 * time.Second,
				QueryText:    "UPDATE orders SET status = 'closed' WHERE id = 1",
			},
		},
		Locks: []client.Lock{
			{
				BlockedPID:   101,
				BlockingPID:  100,
				BlockedUser:  "app",
				LockType:     "tuple",
				Mode:         "ExclusiveLock",
				WaitDuration: 4 * time.Second,
			},
		},
	}
	src := &richFake{
		Fake: base,
		maint: &client.MaintenanceStatus{
			FreezeMaxAge: 200_000_000,
			Jobs: []client.MaintenanceJob{
				{PID: 200, Kind: "vacuum", Table: "public.orders", Phase: "scanning heap", Wraparound: true},
			},
			Databases: []client.DatabaseAge{
				{Name: "appdb", XIDAge: 150_000_000},
			},
			Tables: []client.TableMaintenance{
				{Schema: "public", Name: "orders", Live: 1000, Dead: 5000, XIDAge: 120_000_000, FreezeMaxAge: 200_000_000},
			},
		},
	}

	reg := NewPostgresTools(src, nil)
	for _, spec := range reg.List() {
		if !spec.ReadOnly {
			t.Errorf("built-in diagnostic tool %q must be ReadOnly", spec.Name)
		}
	}

	// 1. list_active_queries
	spec, _ := reg.Get("list_active_queries")
	out, err := spec.Execute(ctx, map[string]any{"min_duration_ms": 1000})
	if err != nil || !strings.Contains(out, "pid=101") || !strings.Contains(out, "blocked_by=100") {
		t.Fatalf("list_active_queries unexpected: out=%q err=%v", out, err)
	}

	// 2. blocking_tree
	spec, _ = reg.Get("blocking_tree")
	out, err = spec.Execute(ctx, nil)
	if err != nil || !strings.Contains(out, "root pid=100") || !strings.Contains(out, "waiter pid=101") {
		t.Fatalf("blocking_tree unexpected: out=%q err=%v", out, err)
	}

	// 3. explain_query (must never set ConfirmedRisk automatically)
	spec, _ = reg.Get("explain_query")
	out, err = spec.Execute(ctx, map[string]any{"sql": "SELECT * FROM orders"})
	if err != nil || !strings.Contains(out, "Seq Scan on orders") {
		t.Fatalf("explain_query unexpected: out=%q err=%v", out, err)
	}
	if src.lastExplainReq.ConfirmedRisk {
		t.Fatalf("explain_query must never set ConfirmedRisk=true automatically")
	}

	// 4. maintenance_status
	spec, _ = reg.Get("maintenance_status")
	out, err = spec.Execute(ctx, nil)
	if err != nil || !strings.Contains(out, "public.orders") || !strings.Contains(out, "wraparound=true") {
		t.Fatalf("maintenance_status unexpected: out=%q err=%v", out, err)
	}

	// 5. validate_cel_rule
	spec, _ = reg.Get("validate_cel_rule")
	out, err = spec.Execute(ctx, map[string]any{
		"resource": "query",
		"when":     "state == 'active' && duration > duration('30s')",
		"action":   "log",
	})
	if err != nil || !strings.Contains(out, "is valid") {
		t.Fatalf("validate_cel_rule valid case unexpected: out=%q err=%v", out, err)
	}
	out, err = spec.Execute(ctx, map[string]any{
		"resource": "query",
		"when":     "query.nonexistent_field > 1",
		"action":   "log",
	})
	if err != nil || !strings.Contains(out, "[error]") {
		t.Fatalf("validate_cel_rule invalid case unexpected: out=%q err=%v", out, err)
	}

	// Also verify watch.Feed is preferred when populated.
	feed := &hubFeed{}
	feed.Publish(watch.Snapshot{
		Queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 999, User: "snap", State: "active"}, QueryText: "SELECT 999"}},
	})
	regWithFeed := NewPostgresTools(src, feed)
	spec, _ = regWithFeed.Get("list_active_queries")
	out, err = spec.Execute(ctx, nil)
	if err != nil || !strings.Contains(out, "pid=999") {
		t.Fatalf("list_active_queries did not read from snapshot.Feed: out=%q err=%v", out, err)
	}
}

type hubFeed struct {
	watch.Hub
}

func (*hubFeed) Refresh() {}

type scriptedProvider struct {
	turns []ProviderResponse
	idx   int
}

func (p *scriptedProvider) Complete(_ context.Context, _ ProviderRequest) (ProviderResponse, error) {
	if p.idx >= len(p.turns) {
		return ProviderResponse{Text: "done"}, nil
	}
	r := p.turns[p.idx]
	p.idx++
	return r, nil
}

func TestSessionOfflineAndApprovalFlows(t *testing.T) {
	ctx := context.Background()
	fake := &clienttest.Fake{
		Queries: []client.Query{
			{ResourceBase: client.ResourceBase{PID: 42, User: "demo", State: "active"}, Duration: 3 * time.Second, QueryText: "SELECT pg_sleep(3)"},
		},
	}

	// OfflineProvider works with zero API key.
	sess := NewSession(SessionConfig{
		Authorizer: Authorizer{Mode: ModeSafety, SessionReadOnly: true},
		Registry:   NewPostgresTools(fake, nil),
	})
	reply, err := sess.Send(ctx, "show active queries")
	if err != nil || !strings.Contains(reply, "pid=42") {
		t.Fatalf("offline session Send unexpected: reply=%q err=%v", reply, err)
	}

	// Mutating tool in ModeSafety pauses for approval, then executes on ApprovePending.
	mutated := false
	reg := NewToolRegistry()
	reg.Register(ToolSpec{
		Name:     "cancel_query",
		ReadOnly: false,
		Execute: func(context.Context, map[string]any) (string, error) {
			mutated = true
			return "canceled", nil
		},
	})

	prov := &scriptedProvider{
		turns: []ProviderResponse{
			{ToolCalls: []ToolCall{{ID: "c1", Name: "cancel_query"}}},
			{Text: "query canceled"},
		},
	}
	sess2 := NewSession(SessionConfig{
		Authorizer: Authorizer{Mode: ModeSafety, SessionReadOnly: false},
		Registry:   reg,
		Provider:   prov,
	})
	reply, err = sess2.Send(ctx, "cancel it")
	if err != nil || !strings.Contains(reply, "Approval required") {
		t.Fatalf("expected approval prompt, got reply=%q err=%v", reply, err)
	}
	if mutated || sess2.Pending() == nil {
		t.Fatalf("mutating tool should not have executed before approval")
	}

	reply, err = sess2.ApprovePending(ctx)
	if err != nil || !mutated || reply != "query canceled" {
		t.Fatalf("ApprovePending failed: reply=%q mutated=%v err=%v", reply, mutated, err)
	}

	// Mutating tool on ReadOnly session is denied even in ModeDanger.
	mutated = false
	provRO := &scriptedProvider{
		turns: []ProviderResponse{
			{ToolCalls: []ToolCall{{ID: "c2", Name: "cancel_query"}}},
			{Text: "could not cancel"},
		},
	}
	sessRO := NewSession(SessionConfig{
		Authorizer: Authorizer{Mode: ModeDanger, SessionReadOnly: true},
		Registry:   reg,
		Provider:   provRO,
	})
	_, err = sessRO.Send(ctx, "cancel it")
	if err != nil {
		t.Fatalf("sessRO.Send: %v", err)
	}
	if mutated {
		t.Fatalf("mutating tool executed on read-only session in ModeDanger!")
	}
}
