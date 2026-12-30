package render

import (
	"fmt"

	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
)

// Connections renders connection groups: how many sessions one user has open
// from one application in one state.
type Connections struct{}

// Header returns the columns.
func (Connections) Header() model1.Header {
	return model1.Columns("USER", "*APPLICATION", "STATE", "COUNT")
}

// Render fills row for one group.
func (Connections) Render(c client.ConnectionGroup, row *model1.Row) bool {
	// Plain white, where the other lists use theme.ColorFg: this is the color
	// these rows have always had, and unlike the theme's it does not follow
	// the skin.
	row.Add(tcell.ColorWhite, c.User, c.App, c.State, fmt.Sprintf("%d", c.Count))
	return true
}
