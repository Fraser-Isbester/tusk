package view

import (
	"errors"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// SlowQueries is the slow queries view.
type SlowQueries struct {
	*Browser[client.SlowQuery]
}

// NewSlowQueriesView creates a new SlowQueries view.
func NewSlowQueriesView(database client.Source, clock watch.Clock) *SlowQueries {
	v := &SlowQueries{newPolledBrowser(dao.NewSlowQueries(database), clock, 10*time.Second, "slow queries", ui.RestoreKey,
		func() render.Renderer[client.SlowQuery] { return render.SlowQueries{} })}
	// A server without pg_stat_statements answered fine: that is a missing
	// feature the view explains itself, not a connection problem, so it must
	// not paint the connection indicator as degraded. The table's own status
	// still records the failure.
	v.model.MapHealth(func(err error) error {
		if isExtensionMissing(err) {
			return nil
		}
		return err
	})
	v.notes = slowQueryNotes
	return v
}

// SelectedQuery returns the statement at the selected row.
func (v *SlowQueries) SelectedQuery() (client.SlowQuery, bool) { return v.Selected() }

func isExtensionMissing(err error) bool {
	var ext health.ExtensionError
	return errors.As(err, &ext)
}

// extensionHelp is shown in place of the table when pg_stat_statements is not
// usable and nothing has ever loaded. Both causes (not created in this
// database, created but not preloaded) end in the same fix.
var extensionHelp = []string{
	"pg_stat_statements is not available on this server.",
	"",
	"It records per-statement timing and is what this view reads. To enable it:",
	"",
	"  1. Add it to shared_preload_libraries in postgresql.conf:",
	"       shared_preload_libraries = 'pg_stat_statements'",
	"  2. Restart PostgreSQL. A reload is not enough.",
	"  3. In the database tusk connects to, run:",
	"       CREATE EXTENSION pg_stat_statements;",
	"",
	"Managed services (RDS, Cloud SQL, ...) set the preload through their parameter groups or flags.",
}

// slowQueryNotes says why the table has no statements: how to enable the
// extension when the server never had it, or that there is nothing to list.
// Any other failure is left to the table's own "Cannot load" row, and once
// anything has loaded a failure shows the stale rows instead.
func slowQueryNotes(c NoteContext) []model1.Note {
	switch {
	case c.Status.Err != nil && !c.Status.Loaded() && isExtensionMissing(c.Status.Err):
		notes := make([]model1.Note, len(extensionHelp))
		for i, line := range extensionHelp {
			color := theme.ColorFg
			if i == 0 {
				color = theme.ColorYellow
			}
			notes[i] = model1.Note{Text: render.EscapeTags(line), Color: color, Expand: true}
		}
		return notes
	case c.Rows == 0 && c.Status.Err == nil && c.Status.Loaded():
		if c.Filter != "" {
			return []model1.Note{mutedNote("No statements match the filter.")}
		}
		return []model1.Note{mutedNote("pg_stat_statements has not recorded any statements yet.")}
	}
	return nil
}
