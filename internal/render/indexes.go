package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Indexes renders index usage. An index nothing has scanned is red, one that
// is hardly scanned yellow.
type Indexes struct{}

// Header returns the columns.
func (Indexes) Header() model1.Header {
	return model1.Columns("TABLE", "*INDEX", "SCANS", "SIZE")
}

// Render fills row for one index.
func (Indexes) Render(idx client.IndexInfo, row *model1.Row) bool {
	color := theme.ColorFg
	switch {
	case idx.Scans == 0:
		color = theme.ColorRed
	case idx.Scans < 100:
		color = theme.ColorYellow
	}
	row.Add(color, idx.Table, idx.IndexName, fmt.Sprintf("%d", idx.Scans), FormatSize(idx.Size))
	return true
}
