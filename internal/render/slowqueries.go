package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// SlowQueries renders pg_stat_statements rows. A statement whose text the
// server withheld is shown as a muted label saying what is missing.
type SlowQueries struct{}

// Header returns the columns.
func (SlowQueries) Header() model1.Header {
	return model1.Columns("*QUERY", "DB", "CALLS", "TOTAL", "MEAN", "ROWS/CALL", "HIT%")
}

// Render fills row for one statement.
func (SlowQueries) Render(s client.SlowQuery, row *model1.Row) bool {
	rowsPerCall := int64(0)
	if s.Calls > 0 {
		rowsPerCall = s.Rows / s.Calls
	}
	calls := fmt.Sprintf("%d", s.Calls)
	total := FormatMillis(s.TotalTime)
	mean := FormatMillis(s.MeanTime)
	perCall := fmt.Sprintf("%d", rowsPerCall)
	hit := fmt.Sprintf("%.1f%%", s.HitRatio()*100)

	text, textColor := CollapseSpace(s.Query), theme.ColorFg
	if s.Restricted() {
		text, textColor = restrictedLabel, ColorMuted
	}

	row.ID = slowKey(s)
	// The statement and the database name are the server's text and go
	// through tview's tag parser: escaped, a bracketed literal stays as it is.
	row.Add(textColor, EscapeTags(Truncate(text, 80)))
	row.Add(theme.ColorFg, EscapeTags(OrDash(s.Database)), calls, total, mean, perCall, hit)
	// A filter searches the whole statement, not the part that fits the
	// column, and the user, which has no column.
	row.Match = []string{text, s.Database, s.User, calls, total, mean, perCall, hit}
	return true
}

// restrictedLabel is shown for a statement whose text the server withheld.
const restrictedLabel = client.InsufficientPrivilegeText + " (needs pg_read_all_stats)"

// slowKey identifies a statement across refreshes. The server hides the
// queryid of statements the role may not see, so those share a key per
// database and user; that is enough to keep a cursor near where it was.
func slowKey(s client.SlowQuery) string {
	return fmt.Sprintf("%d/%s/%s", s.QueryID, s.Database, s.User)
}
