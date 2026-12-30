package view

import (
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Tables is the tables view.
type Tables struct {
	*Browser[client.TableInfo]
}

// NewTablesView creates a new Tables view.
func NewTablesView(database client.Source, clock watch.Clock) *Tables {
	return &Tables{newPolledBrowser(dao.NewTables(database), clock, 30*time.Second, "tables", ui.RestoreIndex,
		func() render.Renderer[client.TableInfo] { return render.Tables{} })}
}

// SelectedTable returns the table on the row under the cursor: the row as it
// is drawn, so a filter that hides the rows above it does not change which
// table Enter opens.
func (v *Tables) SelectedTable() (client.TableInfo, bool) { return v.Selected() }
