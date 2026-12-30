package view

import (
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Roles is the roles view.
type Roles struct {
	*Browser[client.RoleInfo]
}

// NewRolesView creates a new Roles view.
func NewRolesView(database client.Source, clock watch.Clock) *Roles {
	return &Roles{newPolledBrowser(dao.NewRoles(database), clock, 10*time.Second, "roles", ui.RestoreKey,
		func() render.Renderer[client.RoleInfo] { return render.Roles{} })}
}

// SelectedRole returns the role name at the currently selected row.
func (v *Roles) SelectedRole() (string, bool) {
	r, ok := v.Selected()
	return r.Name, ok
}
