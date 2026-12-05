package rules

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
)

// Severity classifies a validation Finding.
type Severity string

// Finding severities. Errors make a rule unusable (BuildRules would reject it
// or it could never behave as intended); warnings are risky-but-legal;
// info is purely informational.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Finding is one validation result for a rule. Rule is the rule's name (or
// "#<n>" for the nth rule, 1-based, when it has no name). Field is the YAML
// field the finding concerns ("name", "resource", "when", "action",
// "cooldown", "enabled").
type Finding struct {
	Rule     string   `json:"rule"`
	Severity Severity `json:"severity"`
	Field    string   `json:"field"`
	Message  string   `json:"message"`
}

// ActionNames lists the action names accepted in rule configs.
var ActionNames = []string{"terminate", "cancel", "log"}

// ResourceNames lists the resource types accepted in rule configs.
var ResourceNames = []ResourceType{ResourceQuery, ResourceTransaction, ResourceLock}

// Validate statically checks a profile's rule configs without touching a
// database. It compiles each expression with the same CEL environments the
// engine uses and reports every problem it finds (it does not stop at the
// first). Findings are returned in rule order. Rule names are checked for
// uniqueness within cfgs, so pass one profile's rules at a time.
func Validate(cfgs []RuleConfig) []Finding {
	var out []Finding
	seen := make(map[string]bool, len(cfgs))

	for i, cfg := range cfgs {
		label := cfg.Name
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		add := func(sev Severity, field, format string, args ...any) {
			out = append(out, Finding{Rule: label, Severity: sev, Field: field, Message: fmt.Sprintf(format, args...)})
		}

		switch {
		case cfg.Name == "":
			add(SeverityError, "name", "rule has no name")
		case seen[cfg.Name]:
			add(SeverityError, "name", "duplicate rule name %q", cfg.Name)
		}
		seen[cfg.Name] = true

		if cfg.Enabled != nil && !*cfg.Enabled {
			add(SeverityInfo, "enabled", "rule is disabled and will not be evaluated")
		}

		validateExpression(cfg, add)

		if cfg.Action == "" {
			add(SeverityError, "action", "action is required (one of: %s)", strings.Join(ActionNames, ", "))
		} else if _, err := resolveAction(cfg.Action); err != nil {
			add(SeverityError, "action", "unknown action %q (one of: %s)", cfg.Action, strings.Join(ActionNames, ", "))
		}

		cooldown, cooldownOK := validateCooldown(cfg, add)

		if cfg.Action == "terminate" && !cfg.DryRun && cooldownOK && cooldown == 0 {
			add(SeverityWarning, "cooldown", "terminate rule is live (no dry_run) and has no cooldown; it will act on every evaluation tick")
		}
	}
	return out
}

type addFunc func(sev Severity, field, format string, args ...any)

func validateExpression(cfg RuleConfig, add addFunc) {
	var env *cel.Env
	if cfg.Resource == "" {
		add(SeverityError, "resource", "resource is required (one of: %s)", joinResources())
	} else {
		var err error
		env, err = EnvForResource(ResourceType(cfg.Resource))
		if err != nil {
			add(SeverityError, "resource", "unknown resource %q (one of: %s)", cfg.Resource, joinResources())
		}
	}

	if strings.TrimSpace(cfg.When) == "" {
		add(SeverityError, "when", "expression is empty")
		return
	}
	if env == nil {
		return // can't type-check without a known resource
	}

	ast, issues := env.Compile(cfg.When)
	if issues != nil && issues.Err() != nil {
		add(SeverityError, "when", "%s", issues.Err())
		return
	}
	if ast.OutputType() != cel.BoolType {
		add(SeverityError, "when", "expression must return bool, got %s", ast.OutputType())
		return
	}
	if e := ast.NativeRep().Expr(); e.Kind() == celast.LiteralKind {
		if b, ok := e.AsLiteral().Value().(bool); ok {
			if b {
				add(SeverityWarning, "when", "expression is constant true; the rule matches every %s", cfg.Resource)
			} else {
				add(SeverityWarning, "when", "expression is constant false; the rule can never match")
			}
		}
	}
}

func validateCooldown(cfg RuleConfig, add addFunc) (time.Duration, bool) {
	if cfg.Cooldown == "" {
		return 0, true
	}
	d, err := time.ParseDuration(cfg.Cooldown)
	if err != nil {
		add(SeverityError, "cooldown", "invalid cooldown %q: %v", cfg.Cooldown, err)
		return 0, false
	}
	if d < 0 {
		add(SeverityError, "cooldown", "cooldown %q must not be negative", cfg.Cooldown)
		return 0, false
	}
	return d, true
}

func joinResources() string {
	names := make([]string, len(ResourceNames))
	for i, r := range ResourceNames {
		names[i] = string(r)
	}
	return strings.Join(names, ", ")
}

// HasErrors reports whether any finding has error severity.
func HasErrors(fs []Finding) bool {
	for _, f := range fs {
		if f.Severity == SeverityError {
			return true
		}
	}
	return false
}
