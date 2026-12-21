package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// DefaultMaxSteps bounds tool-call iterations per user turn.
const DefaultMaxSteps = 6

// Role identifies the speaker of a transcript entry.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
	RoleSystem    Role = "system"
)

// Entry is one message in an agent conversation transcript.
type Entry struct {
	Role       Role
	Text       string
	ToolName   string
	ToolCallID string
	IsError    bool
	At         time.Time
}

// ToolCall is a model's request to invoke a registered tool.
type ToolCall struct {
	ID   string
	Name string
	Args map[string]any
	// FromToolResult marks a tool call that originated from a tool's own output.
	// Authorizer always denies these so tool results can never self-approve.
	FromToolResult bool
}

// ProviderRequest is sent to a Provider to produce the next assistant turn.
type ProviderRequest struct {
	Messages []Entry
	Tools    []ToolSpec
}

// ProviderResponse is the model's reply: either final text, tool calls, or both.
type ProviderResponse struct {
	Text      string
	ToolCalls []ToolCall
}

// Provider generates assistant responses and tool calls.
type Provider interface {
	Complete(ctx context.Context, req ProviderRequest) (ProviderResponse, error)
}

// PendingAction is a mutating tool call waiting for explicit user approval.
type PendingAction struct {
	Call   ToolCall
	Spec   ToolSpec
	Reason string
}

// Session manages a troubleshooting conversation, transcript, tool dispatch,
// and safety authorization.
type Session struct {
	mu         sync.Mutex
	authorizer Authorizer
	registry   *ToolRegistry
	provider   Provider
	redactor   *Redactor
	maxSteps   int
	now        func() time.Time

	transcript []Entry
	pending    *PendingAction
}

// SessionConfig configures a new agent Session.
type SessionConfig struct {
	Authorizer Authorizer
	Registry   *ToolRegistry
	Provider   Provider
	Redactor   *Redactor
	MaxSteps   int
	Now        func() time.Time
}

// NewSession constructs a Session with sensible defaults. If Provider is nil,
// OfflineProvider is used so the agent works without an API key or in --demo.
func NewSession(cfg SessionConfig) *Session {
	reg := cfg.Registry
	if reg == nil {
		reg = NewToolRegistry()
	}
	prov := cfg.Provider
	if prov == nil {
		prov = OfflineProvider{}
	}
	red := cfg.Redactor
	if red == nil {
		red = NewRedactor()
	}
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Session{
		authorizer: cfg.Authorizer,
		registry:   reg,
		provider:   prov,
		redactor:   red,
		maxSteps:   maxSteps,
		now:        now,
	}
}

// Mode returns the session's current approval mode.
func (s *Session) Mode() Mode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authorizer.Mode
}

// SetMode updates the session's approval mode.
func (s *Session) SetMode(m Mode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authorizer.Mode = m
}

// Pending returns a copy of the pending approval action, if any.
func (s *Session) Pending() *PendingAction {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return nil
	}
	cp := *s.pending
	return &cp
}

// Entries returns a copy of the conversation transcript.
func (s *Session) Entries() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, len(s.transcript))
	copy(out, s.transcript)
	return out
}

// Send appends a user message and runs the provider/tool loop until the
// assistant replies or pauses for user approval.
func (s *Session) Send(ctx context.Context, userPrompt string) (string, error) {
	s.mu.Lock()
	if s.pending != nil {
		s.mu.Unlock()
		return "", errors.New("an action is waiting for approval; approve or deny it first")
	}
	s.appendLocked(Entry{
		Role: RoleUser,
		Text: s.redactor.Redact(userPrompt),
		At:   s.now(),
	})
	s.mu.Unlock()

	return s.runLoop(ctx)
}

// ApprovePending executes the pending mutating tool call after re-checking
// hard invariants (read-only session and tool-result self-approval), then
// resumes the conversation loop.
func (s *Session) ApprovePending(ctx context.Context) (string, error) {
	s.mu.Lock()
	p := s.pending
	if p == nil {
		s.mu.Unlock()
		return "", errors.New("no pending action to approve")
	}
	// Re-check hard invariants: user approval cannot bypass a read-only
	// session or a tool-result self-approval.
	if p.Call.FromToolResult {
		s.pending = nil
		s.appendLocked(Entry{
			Role:       RoleTool,
			ToolName:   p.Call.Name,
			ToolCallID: p.Call.ID,
			Text:       "denied: tool results cannot self-approve actions",
			IsError:    true,
			At:         s.now(),
		})
		s.mu.Unlock()
		return "", errors.New("tool results cannot self-approve actions")
	}
	if !p.Spec.ReadOnly && s.authorizer.SessionReadOnly {
		s.pending = nil
		s.appendLocked(Entry{
			Role:       RoleTool,
			ToolName:   p.Call.Name,
			ToolCallID: p.Call.ID,
			Text:       "denied: session is read-only",
			IsError:    true,
			At:         s.now(),
		})
		s.mu.Unlock()
		return "", errors.New("session is read-only: mutating actions are not permitted")
	}
	s.pending = nil
	s.mu.Unlock()

	s.executeTool(ctx, p.Spec, p.Call)
	return s.runLoop(ctx)
}

// DenyPending cancels the pending action and records the denial in the transcript.
func (s *Session) DenyPending() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return errors.New("no pending action to deny")
	}
	p := s.pending
	s.pending = nil
	s.appendLocked(Entry{
		Role:       RoleTool,
		ToolName:   p.Call.Name,
		ToolCallID: p.Call.ID,
		Text:       "denied by user",
		IsError:    true,
		At:         s.now(),
	})
	return nil
}

func (s *Session) runLoop(ctx context.Context) (string, error) {
	for step := 0; step < s.maxSteps; step++ {
		s.mu.Lock()
		req := ProviderRequest{
			Messages: append([]Entry(nil), s.transcript...),
			Tools:    s.registry.List(),
		}
		prov := s.provider
		s.mu.Unlock()

		resp, err := prov.Complete(ctx, req)
		if err != nil {
			return "", s.redactor.RedactError(err)
		}

		if len(resp.ToolCalls) == 0 {
			text := s.redactor.Redact(resp.Text)
			s.mu.Lock()
			s.appendLocked(Entry{
				Role: RoleAssistant,
				Text: text,
				At:   s.now(),
			})
			s.mu.Unlock()
			return text, nil
		}

		for _, tc := range resp.ToolCalls {
			spec, ok := s.registry.Get(tc.Name)
			if !ok {
				s.mu.Lock()
				s.appendLocked(Entry{
					Role:       RoleTool,
					ToolName:   tc.Name,
					ToolCallID: tc.ID,
					Text:       fmt.Sprintf("unknown tool %q", tc.Name),
					IsError:    true,
					At:         s.now(),
				})
				s.mu.Unlock()
				continue
			}

			s.mu.Lock()
			auth := s.authorizer
			s.mu.Unlock()

			dec := auth.Authorize(ActionRequest{
				Tool:            tc.Name,
				ReadOnlyTool:    spec.ReadOnly,
				SessionReadOnly: auth.SessionReadOnly,
				FromToolResult:  tc.FromToolResult,
			})

			switch dec.Kind {
			case DecisionAllow:
				s.executeTool(ctx, spec, tc)
			case DecisionDeny:
				s.mu.Lock()
				s.appendLocked(Entry{
					Role:       RoleTool,
					ToolName:   tc.Name,
					ToolCallID: tc.ID,
					Text:       "denied: " + dec.Reason,
					IsError:    true,
					At:         s.now(),
				})
				s.mu.Unlock()
			case DecisionNeedsApproval:
				msg := fmt.Sprintf("Approval required to run %q: %s", tc.Name, dec.Reason)
				s.mu.Lock()
				s.pending = &PendingAction{
					Call:   tc,
					Spec:   spec,
					Reason: dec.Reason,
				}
				s.appendLocked(Entry{
					Role: RoleAssistant,
					Text: msg,
					At:   s.now(),
				})
				s.mu.Unlock()
				return msg, nil
			}
		}
	}

	return "", fmt.Errorf("agent exceeded maximum tool steps (%d)", s.maxSteps)
}

func (s *Session) executeTool(ctx context.Context, spec ToolSpec, tc ToolCall) {
	out, err := spec.Execute(ctx, tc.Args)
	entry := Entry{
		Role:       RoleTool,
		ToolName:   tc.Name,
		ToolCallID: tc.ID,
		At:         s.now(),
	}
	if err != nil {
		entry.IsError = true
		entry.Text = s.redactor.Redact(err.Error())
	} else {
		entry.Text = s.redactor.Redact(out)
	}
	s.mu.Lock()
	s.appendLocked(entry)
	s.mu.Unlock()
}

func (s *Session) appendLocked(e Entry) {
	s.transcript = append(s.transcript, e)
}

// OfflineProvider is a deterministic, zero-network provider for --demo mode,
// tests, and users without an API key configured. It routes common Postgres
// troubleshooting prompts to the built-in read-only diagnostic tools.
type OfflineProvider struct{}

// Complete inspects the latest message and either invokes a matching
// diagnostic tool or summarizes the tool output.
func (OfflineProvider) Complete(_ context.Context, req ProviderRequest) (ProviderResponse, error) {
	if len(req.Messages) == 0 {
		return ProviderResponse{Text: "Ask me about active queries, blocking trees, EXPLAIN plans, maintenance/vacuum, or CEL rules."}, nil
	}

	last := req.Messages[len(req.Messages)-1]
	if last.Role == RoleTool {
		if last.IsError {
			return ProviderResponse{
				Text: fmt.Sprintf("Tool %s reported an error: %s", last.ToolName, last.Text),
			}, nil
		}
		return ProviderResponse{
			Text: fmt.Sprintf("Results from %s:\n%s", last.ToolName, last.Text),
		}, nil
	}

	q := strings.ToLower(last.Text)
	switch {
	case strings.Contains(q, "block") || strings.Contains(q, "lock"):
		return ProviderResponse{
			ToolCalls: []ToolCall{{ID: "offline-1", Name: "blocking_tree"}},
		}, nil
	case strings.Contains(q, "vacuum") || strings.Contains(q, "maint") || strings.Contains(q, "xid") || strings.Contains(q, "freeze"):
		return ProviderResponse{
			ToolCalls: []ToolCall{{ID: "offline-1", Name: "maintenance_status"}},
		}, nil
	case strings.Contains(q, "explain"):
		sql := extractSQLAfterKeyword(last.Text, "explain")
		if sql == "" {
			return ProviderResponse{Text: "Provide a SQL statement after 'explain' (for example: explain SELECT 1)."}, nil
		}
		return ProviderResponse{
			ToolCalls: []ToolCall{{
				ID:   "offline-1",
				Name: "explain_query",
				Args: map[string]any{"sql": sql},
			}},
		}, nil
	case strings.Contains(q, "rule") || strings.Contains(q, "cel"):
		return ProviderResponse{
			ToolCalls: []ToolCall{{
				ID:   "offline-1",
				Name: "validate_cel_rule",
				Args: map[string]any{
					"resource": "query",
					"when":     "state == 'active' && duration > duration('30s')",
					"action":   "log",
				},
			}},
		}, nil
	case strings.Contains(q, "query") || strings.Contains(q, "queries") || strings.Contains(q, "slow") || strings.Contains(q, "active"):
		return ProviderResponse{
			ToolCalls: []ToolCall{{ID: "offline-1", Name: "list_active_queries"}},
		}, nil
	default:
		return ProviderResponse{
			Text: "Offline Postgres assistant ready. Try asking about: active queries, blocking locks, maintenance/vacuum status, explain <SQL>, or CEL rule validation.",
		}, nil
	}
}

func extractSQLAfterKeyword(text, kw string) string {
	lower := strings.ToLower(text)
	idx := strings.Index(lower, kw)
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(text[idx+len(kw):])
}
