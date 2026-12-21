package agent

import "strings"

// Mode controls how the agent approves actions. No mode ever opens what is
// closed: read-only sessions always forbid mutating actions, and tool results
// can never self-approve an action.
type Mode int

const (
	// ModeSafety asks the user before every mutating action.
	ModeSafety Mode = iota
	// ModeAuto auto-approves read-only tools and asks the user for mutations.
	ModeAuto
	// ModeDanger approves allowed mutations without prompting.
	ModeDanger

	numModes
)

var modeNames = [numModes]string{"safety", "auto", "danger"}

var modeAliases = map[string]Mode{"skip": ModeDanger}

// String returns the canonical name of the mode.
func (m Mode) String() string {
	if m < 0 || m >= numModes {
		return "unknown"
	}
	return modeNames[m]
}

// Next cycles to the next mode.
func (m Mode) Next() Mode {
	if m < 0 || m >= numModes {
		return ModeSafety
	}
	return (m + 1) % numModes
}

// ParseMode parses a mode name or alias. Unknown names return ModeSafety, false.
func ParseMode(s string) (Mode, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	for i, n := range modeNames {
		if n == s {
			return Mode(i), true
		}
	}
	if m, ok := modeAliases[s]; ok {
		return m, true
	}
	return ModeSafety, false
}

// DecisionKind is the outcome of an authorization check.
type DecisionKind int

const (
	// DecisionDeny refuses the action outright.
	DecisionDeny DecisionKind = iota
	// DecisionNeedsApproval requires explicit user confirmation before running.
	DecisionNeedsApproval
	// DecisionAllow permits the action to run immediately.
	DecisionAllow
)

// String returns a human-readable name for the decision kind.
func (d DecisionKind) String() string {
	switch d {
	case DecisionAllow:
		return "allow"
	case DecisionDeny:
		return "deny"
	case DecisionNeedsApproval:
		return "needs_approval"
	default:
		return "unknown"
	}
}

// Decision is the result of Authorizer.Authorize.
type Decision struct {
	Kind   DecisionKind
	Reason string
}

// ActionRequest describes a tool invocation to be authorized.
type ActionRequest struct {
	Tool string
	// ReadOnlyTool is true when the tool only reads state and cannot mutate.
	ReadOnlyTool bool
	// SessionReadOnly is true when the target database session is read-only.
	SessionReadOnly bool
	// FromToolResult is true when the request originated from or was
	// self-approved by a tool's output rather than an explicit user/model step.
	FromToolResult bool
}

// Authorizer enforces the agent's safety invariants and approval mode.
type Authorizer struct {
	Mode            Mode
	SessionReadOnly bool
}

// Authorize decides whether req may proceed.
//
// Hard invariants (never bypassed by any Mode):
//  1. A tool result can never self-approve an action (FromToolResult == true).
//  2. A read-only session never permits mutating actions (!ReadOnlyTool).
func (a Authorizer) Authorize(req ActionRequest) Decision {
	if req.FromToolResult {
		return Decision{
			Kind:   DecisionDeny,
			Reason: "tool results cannot self-approve actions",
		}
	}

	if !req.ReadOnlyTool && (a.SessionReadOnly || req.SessionReadOnly) {
		return Decision{
			Kind:   DecisionDeny,
			Reason: "session is read-only: mutating actions are not permitted",
		}
	}

	if req.ReadOnlyTool {
		return Decision{
			Kind:   DecisionAllow,
			Reason: "read-only diagnostic tool",
		}
	}

	switch a.Mode {
	case ModeDanger:
		return Decision{
			Kind:   DecisionAllow,
			Reason: "mutating action approved by danger mode",
		}
	case ModeAuto:
		return Decision{
			Kind:   DecisionNeedsApproval,
			Reason: "mutating action requires user approval in auto mode",
		}
	default:
		return Decision{
			Kind:   DecisionNeedsApproval,
			Reason: "mutating action requires user approval in safety mode",
		}
	}
}
