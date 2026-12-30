package view

import (
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Connections is the connections view. The App registers it as "sessions",
// which is also the name its fetches are reported to the health tracker under.
type Connections struct {
	*Browser[client.ConnectionGroup]
}

// NewConnectionsView creates a new Connections view.
func NewConnectionsView(database client.Source, clock watch.Clock) *Connections {
	// A floor of 0: a fast view, fetched on every tick of the refresh interval.
	return &Connections{newPolledBrowser(dao.NewConnections(database), clock, 0, "sessions", ui.RestoreIndex,
		func() render.Renderer[client.ConnectionGroup] { return render.Connections{} })}
}

// SelectedUser returns the user from the currently selected connection group.
func (v *Connections) SelectedUser() (string, bool) {
	c, ok := v.Selected()
	return c.User, ok
}
