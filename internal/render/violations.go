package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Violations renders the violation history. The status is the violation's
// latest event, colored by how far its action got; a violation that has ended
// is dim throughout.
type Violations struct{}

// Header returns the columns.
func (Violations) Header() model1.Header {
	return model1.Columns("TIME", "RULE", "PID", "*EXPRESSION", "ACTION", "STATUS", "EVENTS")
}

// Render fills row for one violation.
func (Violations) Render(v rules.Violation, row *model1.Row) bool {
	last := v.LastEvent()
	statusColor := theme.ColorDim
	switch last.Kind {
	case rules.EventDetected, rules.EventSkipped:
		statusColor = theme.ColorYellow
	case rules.EventAction:
		statusColor = theme.ColorLabel
	case rules.EventSent, rules.EventError:
		statusColor = theme.ColorRed
	}
	color := theme.ColorFg
	if !v.Active {
		color, statusColor = theme.ColorDim, theme.ColorDim
	}

	row.Add(theme.ColorDim, v.CreatedAt().Format("15:04:05.000"))
	row.Add(color, v.RuleName, fmt.Sprintf("%d", v.Target.Backend.PID))
	row.Add(theme.ColorDim, cutBytes(v.Expression, 60))
	row.Add(color, v.ActionName)
	row.Add(statusColor, string(last.Kind))
	row.Add(color, fmt.Sprintf("%d", len(v.Events)))
	// The table is filtered by rule name and nothing else.
	row.Match = []string{v.RuleName}
	return true
}
