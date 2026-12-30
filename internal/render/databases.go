package render

import (
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Databases renders the databases on the server.
type Databases struct{}

// Header returns the columns.
func (Databases) Header() model1.Header {
	return model1.Columns("*NAME", "SIZE", "OWNER")
}

// Render fills row for one database. The cursor follows a database by its
// name.
func (Databases) Render(d client.DatabaseInfo, row *model1.Row) bool {
	size := "-" // the role may not measure a database it cannot connect to
	if d.Size >= 0 {
		size = FormatSize(d.Size)
	}
	row.ID = d.Name
	// A name can hold anything, so the cells escape it. The filter is tested
	// against the name itself: nobody types the escaped form.
	row.Add(theme.ColorFg, EscapeTags(d.Name), size, EscapeTags(d.Owner))
	row.Match = []string{d.Name, size, d.Owner}
	return true
}
