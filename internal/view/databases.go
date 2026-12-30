package view

import (
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Databases is the databases view.
type Databases struct {
	*Browser[client.DatabaseInfo]
}

// NewDatabasesView creates a new Databases view.
func NewDatabasesView(database client.Source, clock watch.Clock) *Databases {
	return &Databases{newPolledBrowser(dao.NewDatabases(database), clock, 5*time.Second, "databases", ui.RestoreKey,
		func() render.Renderer[client.DatabaseInfo] { return render.Databases{} })}
}

// SelectedDatabase returns the name of the database at the selected row.
func (v *Databases) SelectedDatabase() (string, bool) {
	d, ok := v.Selected()
	return d.Name, ok
}
