package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Roles renders roles and their key privileges.
type Roles struct{}

// Header returns the columns.
func (Roles) Header() model1.Header {
	return model1.Columns("*NAME", "SUPERUSER", "CREATE ROLE", "CREATE DB", "LOGIN", "CONN LIMIT")
}

// Render fills row for one role. The cursor follows a role by its name.
func (Roles) Render(r client.RoleInfo, row *model1.Row) bool {
	limit := fmt.Sprintf("%d", r.ConnLimit)
	if r.ConnLimit == -1 {
		limit = "unlimited"
	}
	superuser := BoolIcon(r.IsSuperuser)
	createRole := BoolIcon(r.CanCreateRole)
	createDB := BoolIcon(r.CanCreateDB)
	login := BoolIcon(r.CanLogin)

	row.ID = r.Name
	// A name can hold anything, so the cell escapes it. The filter is tested
	// against the name itself: nobody types the escaped form.
	row.Add(theme.ColorFg, EscapeTags(r.Name), superuser, createRole, createDB, login, limit)
	row.Match = []string{r.Name, superuser, createRole, createDB, login, limit}
	return true
}
