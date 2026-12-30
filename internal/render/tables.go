package render

import (
	"fmt"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Tables renders per-table statistics. A table with more than a tenth of its
// tuples dead is red, one with more than a twentieth yellow.
type Tables struct{}

// Header returns the columns.
func (Tables) Header() model1.Header {
	return model1.Columns("SCHEMA", "*TABLE", "SIZE", "ROWS", "DEAD%", "SEQ/IDX", "LAST VAC")
}

// Render fills row for one table.
func (Tables) Render(t client.TableInfo, row *model1.Row) bool {
	var deadPct float64
	if total := t.LiveTuples + t.DeadTuples; total > 0 {
		deadPct = float64(t.DeadTuples) / float64(total) * 100
	}

	seqIdx := "seq only"
	if t.IdxScan != 0 {
		seqIdx = fmt.Sprintf("%d/%d", t.SeqScan, t.IdxScan)
	}

	// Whichever vacuum ran last, manual or automatic. The age is worked out as
	// the row is painted, not when it was fetched, so rows kept through a
	// failed fetch still show their true age.
	lastVac := TimeAgo(t.LastVacuum)
	if t.LastAutoVacuum != nil && (t.LastVacuum == nil || t.LastAutoVacuum.After(*t.LastVacuum)) {
		lastVac = TimeAgo(t.LastAutoVacuum)
	}

	// The color goes by the exact share, not the rounded one in the cell.
	color := theme.ColorFg
	switch {
	case deadPct > 10:
		color = theme.ColorRed
	case deadPct > 5:
		color = theme.ColorYellow
	}
	row.Add(color,
		t.Schema,
		t.Name,
		FormatSize(t.TotalSize),
		fmt.Sprintf("%d", t.LiveTuples),
		fmt.Sprintf("%.1f%%", deadPct),
		seqIdx,
		lastVac,
	)
	return true
}
