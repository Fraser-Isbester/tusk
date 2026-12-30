package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Rules renders the configured rules, each with how often it was breached.
// The breaches are counted from the engine's violations as they are at this
// paint, so the view hands over both lists with every new renderer.
type Rules struct {
	// Violated is the violations open right now, one per PID.
	Violated map[int]rules.Violation
	// Recent is the violation history, closed violations included.
	Recent []rules.Violation
}

// Header returns the columns.
func (Rules) Header() model1.Header {
	return model1.Columns("NAME", "RESOURCE", "*EXPRESSION", "ACTION", "COOLDOWN", "STATUS", "BREACHES")
}

// Render fills row for one rule.
func (r Rules) Render(rule rules.Rule, row *model1.Row) bool {
	breaches := 0
	for _, v := range r.Recent {
		if v.RuleName == rule.Name {
			breaches++
		}
	}
	active := 0
	for _, v := range r.Violated {
		if v.RuleName == rule.Name {
			active++
		}
	}

	cooldown := "--"
	if rule.Cooldown > 0 {
		cooldown = rule.Cooldown.String()
	}

	color := theme.ColorFg
	status, statusColor := "active", theme.ColorGreen
	if rule.DryRun {
		status, statusColor = "dry-run", theme.ColorYellow
	}
	if !rule.Enabled {
		color = theme.ColorDim
		status, statusColor = "disabled", theme.ColorDim
	}

	// A disabled rule dims its row but not this cell: its past breaches still
	// count, and one that is still open is still red.
	breached, breachedColor := fmt.Sprintf("%d", breaches), theme.ColorFg
	if active > 0 {
		breached, breachedColor = fmt.Sprintf("%d (%d active)", breaches, active), theme.ColorRed
	}

	row.Add(color, rule.Name, string(rule.Resource))
	row.Add(theme.ColorDim, cutBytes(rule.Expression, 80))
	row.Add(color, rule.Action.Name(), cooldown)
	row.Add(statusColor, status)
	row.Add(breachedColor, breached)
	return true
}

// cutBytes shortens s to n bytes, the last three of them "..." when it was
// longer. It counts bytes where Truncate counts characters, because that is
// how the rules and violations tables have always cut an expression; a cut can
// therefore land inside a multi-byte character.
func cutBytes(s string, n int) string {
	if len(s) > n {
		return s[:n-3] + "..."
	}
	return s
}
