package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// ToolSpec describes a callable agent tool and its safety metadata.
type ToolSpec struct {
	Name        string
	Description string
	// ReadOnly is true when the tool only inspects state and never mutates.
	ReadOnly bool
	Execute  func(ctx context.Context, args map[string]any) (string, error)
}

// ToolRegistry holds the tools available to an agent session.
type ToolRegistry struct {
	tools map[string]ToolSpec
}

// NewToolRegistry returns an empty ToolRegistry.
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[string]ToolSpec)}
}

// Register adds or replaces a tool in the registry.
func (r *ToolRegistry) Register(spec ToolSpec) {
	r.tools[spec.Name] = spec
}

// Get looks up a tool by name.
func (r *ToolRegistry) Get(name string) (ToolSpec, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// List returns all registered tools sorted by name.
func (r *ToolRegistry) List() []ToolSpec {
	out := make([]ToolSpec, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// NewPostgresTools builds a ToolRegistry populated with tusk's built-in
// read-only Postgres diagnostic tools. feed may be nil, in which case tools
// read directly from src.
func NewPostgresTools(src client.Source, feed watch.Feed) *ToolRegistry {
	reg := NewToolRegistry()
	reg.Register(listActiveQueriesTool(src, feed))
	reg.Register(blockingTreeTool(src, feed))
	reg.Register(explainQueryTool(src))
	reg.Register(maintenanceStatusTool(src))
	reg.Register(validateCELRuleTool())
	return reg
}

func listActiveQueriesTool(src client.Source, feed watch.Feed) ToolSpec {
	return ToolSpec{
		Name:        "list_active_queries",
		Description: "Summarize active, slow, or blocked queries from the current snapshot.",
		ReadOnly:    true,
		Execute: func(ctx context.Context, args map[string]any) (string, error) {
			queries, err := fetchQueries(ctx, src, feed)
			if err != nil {
				return "", err
			}

			minMS := intArg(args, "min_duration_ms", 0)
			limit := intArg(args, "limit", 10)
			if limit <= 0 {
				limit = 10
			}

			filtered := make([]client.Query, 0, len(queries))
			for _, q := range queries {
				if minMS > 0 && q.Duration < time.Duration(minMS)*time.Millisecond {
					continue
				}
				filtered = append(filtered, q)
			}

			sort.Slice(filtered, func(i, j int) bool {
				if filtered[i].Duration != filtered[j].Duration {
					return filtered[i].Duration > filtered[j].Duration
				}
				return filtered[i].PID < filtered[j].PID
			})

			if len(filtered) == 0 {
				return "No active queries matched.", nil
			}

			var b strings.Builder
			shown := min(len(filtered), limit)
			fmt.Fprintf(&b, "Active queries (%d shown of %d):\n", shown, len(filtered))
			for i := 0; i < shown; i++ {
				q := filtered[i]
				blocked := ""
				if q.BlockedBy > 0 {
					blocked = fmt.Sprintf(" blocked_by=%d", q.BlockedBy)
				}
				fmt.Fprintf(&b, "- pid=%d user=%s state=%s dur=%s%s sql=%q\n",
					q.PID, q.User, q.State, q.Duration.Round(time.Millisecond), blocked, compactSQL(q.QueryText, 120))
			}
			return strings.TrimRight(b.String(), "\n"), nil
		},
	}
}

func blockingTreeTool(src client.Source, feed watch.Feed) ToolSpec {
	return ToolSpec{
		Name:        "blocking_tree",
		Description: "Build a summary of the current lock blocking forest.",
		ReadOnly:    true,
		Execute: func(ctx context.Context, _ map[string]any) (string, error) {
			locks, queries, txns, err := fetchBlockingInputs(ctx, src, feed)
			if err != nil {
				return "", err
			}

			roots := blocking.BuildForest(locks, queries, txns)
			if len(roots) == 0 {
				return "No blocking chains detected.", nil
			}

			var b strings.Builder
			fmt.Fprintf(&b, "Blocking forest (%d root(s)):\n", len(roots))
			for _, root := range roots {
				writeBlockingNode(&b, root, 0)
			}
			return strings.TrimRight(b.String(), "\n"), nil
		},
	}
}

func writeBlockingNode(b *strings.Builder, n *blocking.Node, depth int) {
	indent := strings.Repeat("  ", depth)
	flags := ""
	if n.IdleInTransaction() {
		flags += " [idle-in-txn]"
	}
	if n.Cycle {
		flags += " [cycle]"
	}
	if n.Duplicate {
		flags += " [duplicate]"
	}
	if depth == 0 {
		fmt.Fprintf(b, "%s- root pid=%d user=%s state=%s blocked=%d longest_wait=%s%s sql=%q\n",
			indent, n.PID, n.User, n.State, n.Blocked, n.LongestWait.Round(time.Millisecond), flags, compactSQL(n.Query, 100))
	} else {
		fmt.Fprintf(b, "%s- waiter pid=%d user=%s lock=%s(%s) wait=%s%s sql=%q\n",
			indent, n.PID, n.User, n.LockType, n.Mode, n.Wait.Round(time.Millisecond), flags, compactSQL(n.Query, 100))
	}
	for _, child := range n.Children {
		writeBlockingNode(b, child, depth+1)
	}
}

func explainQueryTool(src client.Source) ToolSpec {
	return ToolSpec{
		Name:        "explain_query",
		Description: "Run safe EXPLAIN (never ANALYZE) through tusk's 6-layer planning guard.",
		ReadOnly:    true,
		Execute: func(ctx context.Context, args map[string]any) (string, error) {
			if src == nil {
				return "", errors.New("no database source available")
			}
			sqlText := strings.TrimSpace(stringArg(args, "sql"))
			if sqlText == "" {
				return "", errors.New("sql argument is required")
			}
			database := strings.TrimSpace(stringArg(args, "database"))

			// Never set ConfirmedRisk automatically from an agent tool call;
			// tusk's 6-layer guard will refuse privileged roles unless a human
			// explicitly confirms.
			res, err := src.Explain(ctx, client.ExplainRequest{
				SQL:           sqlText,
				Database:      database,
				Source:        client.FromActivity,
				ConfirmedRisk: false,
			})
			if err != nil {
				return "", err
			}
			if res == nil || strings.TrimSpace(res.Plan) == "" {
				return "EXPLAIN returned an empty plan.", nil
			}
			return res.Plan, nil
		},
	}
}

func maintenanceStatusTool(src client.Source) ToolSpec {
	return ToolSpec{
		Name:        "maintenance_status",
		Description: "Summarize XID freeze risk, dead tuples, active vacuum jobs, and xmin holders.",
		ReadOnly:    true,
		Execute: func(ctx context.Context, _ map[string]any) (string, error) {
			if src == nil {
				return "", errors.New("no database source available")
			}
			st, err := src.GetMaintenance(ctx)
			if err != nil {
				return "", err
			}
			if st == nil {
				return "No maintenance data available.", nil
			}

			var b strings.Builder
			fmt.Fprintf(&b, "Maintenance status (freeze_max_age=%d):\n", st.FreezeMaxAge)
			fmt.Fprintf(&b, "Active jobs: %d\n", len(st.Jobs))
			for i, j := range st.Jobs {
				if i >= 5 {
					break
				}
				phase := j.Phase
				if j.Hidden {
					phase = "hidden"
				}
				fmt.Fprintf(&b, "- job pid=%d kind=%s table=%s phase=%s wraparound=%v\n",
					j.PID, j.Kind, j.Table, phase, j.Wraparound)
			}

			if len(st.Databases) > 0 {
				fmt.Fprintf(&b, "Databases (%d):\n", len(st.Databases))
				for i, d := range st.Databases {
					if i >= 5 {
						break
					}
					fmt.Fprintf(&b, "- db=%s xid_age=%d freeze=%.1f%%\n",
						d.Name, d.XIDAge, d.FreezePercent(st.FreezeMaxAge))
				}
			}

			if len(st.Tables) > 0 {
				fmt.Fprintf(&b, "Top tables (%d):\n", len(st.Tables))
				for i, t := range st.Tables {
					if i >= 5 {
						break
					}
					fmt.Fprintf(&b, "- table=%s.%s dead=%d dead_ratio=%.1f%% xid_age=%d freeze=%.1f%%\n",
						t.Schema, t.Name, t.Dead, t.DeadRatio()*100, t.XIDAge, t.FreezePercent())
				}
			}

			if len(st.Holders) > 0 {
				fmt.Fprintf(&b, "Xmin holders (%d):\n", len(st.Holders))
				for i, h := range st.Holders {
					if i >= 5 {
						break
					}
					fmt.Fprintf(&b, "- kind=%s id=%s age=%d\n", h.Kind, h.ID, h.Age)
				}
			}

			return strings.TrimRight(b.String(), "\n"), nil
		},
	}
}

func validateCELRuleTool() ToolSpec {
	return ToolSpec{
		Name:        "validate_cel_rule",
		Description: "Validate a proposed CEL rule expression against tusk's rules engine.",
		ReadOnly:    true,
		Execute: func(_ context.Context, args map[string]any) (string, error) {
			resource := strings.TrimSpace(stringArg(args, "resource"))
			when := strings.TrimSpace(stringArg(args, "when"))
			action := strings.TrimSpace(stringArg(args, "action"))
			if action == "" {
				action = "log"
			}
			name := strings.TrimSpace(stringArg(args, "name"))
			if name == "" {
				name = "proposed-rule"
			}
			cooldown := strings.TrimSpace(stringArg(args, "cooldown"))

			findings := rules.Validate([]rules.RuleConfig{{
				Name:     name,
				Resource: resource,
				When:     when,
				Action:   action,
				Cooldown: cooldown,
			}})

			if len(findings) == 0 {
				return fmt.Sprintf("Rule %q (%s) is valid.", name, resource), nil
			}

			var b strings.Builder
			hasErr := false
			for _, f := range findings {
				if f.Severity == rules.SeverityError {
					hasErr = true
				}
				fmt.Fprintf(&b, "- [%s] %s: %s\n", f.Severity, f.Field, f.Message)
			}
			header := "Rule validation findings:\n"
			if !hasErr {
				header = "Rule is valid with warnings/notes:\n"
			}
			return header + strings.TrimRight(b.String(), "\n"), nil
		},
	}
}

func fetchQueries(ctx context.Context, src client.Source, feed watch.Feed) ([]client.Query, error) {
	if feed != nil {
		if snap, ok := feed.Latest(); ok && snap.QueriesErr == nil {
			return snap.Queries, nil
		}
	}
	if src == nil {
		return nil, errors.New("no database source or snapshot feed available")
	}
	return src.GetActiveQueries(ctx)
}

func fetchBlockingInputs(ctx context.Context, src client.Source, feed watch.Feed) ([]client.Lock, []client.Query, []client.Transaction, error) {
	if feed != nil {
		if snap, ok := feed.Latest(); ok && snap.LocksErr == nil {
			return snap.Locks, snap.Queries, snap.Transactions, nil
		}
	}
	if src == nil {
		return nil, nil, nil, errors.New("no database source or snapshot feed available")
	}
	locks, err := src.GetLocks(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	queries, err := src.GetActiveQueries(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	txns, err := src.GetTransactions(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return locks, queries, txns, nil
}

func stringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func intArg(args map[string]any, key string, fallback int) int {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return fallback
	}
}

func compactSQL(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxLen > 3 && len(s) > maxLen {
		return s[:maxLen-3] + "..."
	}
	return s
}
