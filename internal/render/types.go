// Package render turns resources into table rows: one renderer per resource,
// named after it, plus the formatting they share. A renderer holds whatever it
// needs beyond the resource itself (the violations of this tick, the current
// time), so it is built fresh for each paint.
package render

import "github.com/fraser-isbester/tusk/internal/model1"

// Renderer turns one kind of resource into table rows.
type Renderer[T any] interface {
	Header() model1.Header
	// Render fills row for o. It returns false for a resource the table does
	// not show at all, such as a system backend.
	Render(o T, row *model1.Row) bool
}

// HistoryRenderer is a Renderer for a resource that keeps showing rows after
// they end, such as queries that just finished.
type HistoryRenderer[T any] interface {
	RenderHistory(o T, row *model1.Row) bool
}

// Sorter is a Renderer whose table can be ordered by a column.
type Sorter[T any] interface {
	// Less returns the order for the named column, or nil when the table does
	// not sort by it.
	Less(column string) func(a, b T) bool
}
