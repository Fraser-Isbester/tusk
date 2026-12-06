package rules

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
)

// MaxPreviewErrors caps how many per-resource evaluation errors a
// PreviewResult keeps verbatim; ErrorCount always holds the true total.
const MaxPreviewErrors = 20

// MaxMatchQueryLen is the rune length a Match's Query is truncated to.
const MaxMatchQueryLen = 120

// Match is one resource a rule matched, reduced to the fields a person needs
// to recognize it. For lock rules the identifying fields describe the blocked
// side (the PID the engine acts on) and BlockingPID/BlockingUser the blocker.
type Match struct {
	Resource     ResourceType  `json:"resource"`
	PID          int           `json:"pid"`
	User         string        `json:"user"`
	App          string        `json:"app"`
	Database     string        `json:"database"`
	State        string        `json:"state"`
	Duration     time.Duration `json:"-"`
	DurationMS   int64         `json:"duration_ms"`
	Query        string        `json:"query"`
	BlockingPID  int           `json:"blocking_pid,omitempty"`
	BlockingUser string        `json:"blocking_user,omitempty"`

	// Identity distinguishes resources across snapshots: (PID, BackendStart)
	// for queries, (PID, XactStart) for transactions, and the blocked/blocking
	// pair plus lock type and mode for locks.
	Identity string `json:"-"`
}

// EvalError is a CEL runtime error for one resource (for example int("abc")
// or a division by zero). The engine treats such a resource as "no match";
// Preview reports it.
type EvalError struct {
	PID     int    `json:"pid"`
	Message string `json:"message"`
}

// PreviewResult is the outcome of evaluating one rule against one snapshot.
type PreviewResult struct {
	Rule       string       `json:"rule"`
	Resource   ResourceType `json:"resource"`
	Evaluated  int          `json:"evaluated"`
	Matches    []Match      `json:"matches"`
	ErrorCount int          `json:"error_count"`
	Errors     []EvalError  `json:"errors"`
}

// CompileWhen compiles a rule expression for a resource type with the same CEL
// environments BuildRules uses, returning the raw CEL error (no rule-name
// prefix) so callers can show it inline. The expression must return bool.
func CompileWhen(resource ResourceType, when string) (cel.Program, error) {
	env, err := EnvForResource(resource)
	if err != nil {
		return nil, err
	}
	ast, issues := env.Compile(when)
	if issues != nil && issues.Err() != nil {
		return nil, issues.Err()
	}
	if ast.OutputType() != cel.BoolType {
		return nil, fmt.Errorf("expression must return bool, got %s", ast.OutputType())
	}
	return env.Program(ast)
}

// Preview evaluates a single compiled rule against snap and reports what it
// would match. It is pure: no engine, no violation store, no database, no
// action. It builds activations with the same functions the engine uses, and
// ignores rule.Enabled so a rule can be previewed before it is enabled.
//
// Unlike Engine.Evaluate, which discards CEL runtime errors (a resource whose
// evaluation fails simply does not match), Preview records each one.
func Preview(rule Rule, snap Snapshot) PreviewResult {
	res, _ := PreviewContext(context.Background(), rule, snap)
	return res
}

// ctxCheckEvery bounds how many resources are evaluated between context checks.
const ctxCheckEvery = 256

// PreviewContext is Preview with cancellation: it stops early and returns
// ctx.Err() (with the partial result) once ctx is done. Used to abandon stale
// work when a preview is superseded.
func PreviewContext(ctx context.Context, rule Rule, snap Snapshot) (PreviewResult, error) {
	res := PreviewResult{
		Rule:     rule.Name,
		Resource: rule.Resource,
		Matches:  []Match{},
		Errors:   []EvalError{},
	}
	if rule.Program == nil {
		res.addError(0, "rule has no compiled program")
		return res, nil
	}

	n := 0
	tick := func() error {
		n++
		if n%ctxCheckEvery == 0 {
			return ctx.Err()
		}
		return nil
	}

	switch rule.Resource {
	case ResourceQuery:
		for _, q := range snap.Queries {
			if err := tick(); err != nil {
				return res, err
			}
			res.Evaluated++
			if res.eval(rule, queryActivation(q), q.PID) {
				res.Matches = append(res.Matches, Match{
					Resource: ResourceQuery, PID: q.PID, User: q.User, App: q.App,
					Database: q.Database, State: q.State, Duration: q.Duration,
					DurationMS: q.Duration.Milliseconds(), Query: previewQuery(q.QueryText),
					Identity: fmt.Sprintf("query:%d:%d", q.PID, q.BackendStart.UnixNano()),
				})
			}
		}
	case ResourceTransaction:
		for _, t := range snap.Transactions {
			if err := tick(); err != nil {
				return res, err
			}
			res.Evaluated++
			if res.eval(rule, transactionActivation(t), t.PID) {
				res.Matches = append(res.Matches, Match{
					Resource: ResourceTransaction, PID: t.PID, User: t.User, App: t.App,
					Database: t.Database, State: t.State, Duration: t.XactDuration,
					DurationMS: t.XactDuration.Milliseconds(), Query: previewQuery(t.QueryText),
					Identity: fmt.Sprintf("transaction:%d:%d", t.PID, t.XactStart.UnixNano()),
				})
			}
		}
	case ResourceLock:
		for _, l := range snap.Locks {
			if err := tick(); err != nil {
				return res, err
			}
			res.Evaluated++
			if res.eval(rule, lockActivation(l), l.BlockedPID) {
				res.Matches = append(res.Matches, Match{
					Resource: ResourceLock, PID: l.BlockedPID, User: l.BlockedUser, App: l.BlockedApp,
					Duration: l.WaitDuration, DurationMS: l.WaitDuration.Milliseconds(),
					Query:       previewQuery(l.BlockedQuery),
					BlockingPID: l.BlockingPID, BlockingUser: l.BlockingUser,
					Identity: fmt.Sprintf("lock:%d:%d:%s:%s", l.BlockedPID, l.BlockingPID, l.LockType, l.Mode),
				})
			}
		}
	default:
		res.addError(0, fmt.Sprintf("unknown resource type %q", rule.Resource))
	}
	return res, nil
}

// eval runs the rule's program on one activation. It returns true on a match;
// a runtime error or a non-bool result is recorded and counts as no match.
func (r *PreviewResult) eval(rule Rule, activation map[string]any, pid int) bool {
	out, _, err := rule.Program.Eval(activation)
	if err != nil {
		r.addError(pid, err.Error())
		return false
	}
	b, ok := out.Value().(bool)
	if !ok {
		r.addError(pid, fmt.Sprintf("expression returned %T, not bool", out.Value()))
		return false
	}
	return b
}

func (r *PreviewResult) addError(pid int, msg string) {
	r.ErrorCount++
	if len(r.Errors) < MaxPreviewErrors {
		r.Errors = append(r.Errors, EvalError{PID: pid, Message: msg})
	}
}

// previewQuery collapses whitespace so a match fits on one line, then
// truncates to MaxMatchQueryLen runes.
func previewQuery(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= MaxMatchQueryLen {
		return s
	}
	return string(r[:MaxMatchQueryLen-3]) + "..."
}
