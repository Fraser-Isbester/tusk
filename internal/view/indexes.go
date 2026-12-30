package view

import (
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Indexes is the index analysis view.
type Indexes struct {
	*Browser[client.IndexInfo]
}

// NewIndexesView creates a new Indexes view.
func NewIndexesView(database client.Source, clock watch.Clock) *Indexes {
	return &Indexes{newPolledBrowser(dao.NewIndexes(database), clock, 30*time.Second, "indexes", ui.RestoreIndex,
		func() render.Renderer[client.IndexInfo] { return render.Indexes{} })}
}
