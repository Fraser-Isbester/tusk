package view

import (
	"slices"
	"sync"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/ui"
)

// TableColumn describes one column of a TableView.
type TableColumn[T any] struct {
	Header    string
	Align     int
	Expansion int
	MaxWidth  int
	SortKey   rune // uppercase rune triggered by Shift+<letter>, 0 if unsortable
	Compare   func(a, b T) int
	Cell      func(T) *tview.TableCell
	Text      func(T) string // fallback when Cell is nil
}

// TableSpec configures a generic TableView[T].
type TableSpec[T any] struct {
	Columns      []TableColumn[T]
	Key          func(T) string
	FilterFields func(T) []string
	Target       func(T) (client.Target, bool)
	DefaultSort  string
	DefaultAsc   bool
	EmptyText    string
	OnKey        func(event *tcell.EventKey) *tcell.EventKey
}

// TableView encapsulates a tview.Table with declarative columns, identity-based
// selection restoration, Shift+<letter> sorting, Filter-based row filtering,
// multi-select marking (Space / Ctrl-A / Esc), and uniform client.Target extraction.
type TableView[T any] struct {
	spec    TableSpec[T]
	table   *tview.Table
	mu      sync.Mutex
	items   []T
	visible []T
	filter  model1.Filter
	sortCol string
	sortAsc bool
	marks   map[string]struct{}
}

// NewTableView constructs a TableView configured by spec.
func NewTableView[T any](spec TableSpec[T]) *TableView[T] {
	tbl := tview.NewTable().
		SetSelectable(true, false).
		SetFixed(1, 0).
		SetSelectedStyle(theme.SelectedStyle)
	tbl.SetBackgroundColor(tcell.ColorDefault)
	tbl.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)

	v := &TableView[T]{
		spec:    spec,
		table:   tbl,
		sortCol: spec.DefaultSort,
		sortAsc: spec.DefaultAsc,
		marks:   make(map[string]struct{}),
	}

	tbl.SetInputCapture(v.handleKey)
	return v
}

// Table returns the underlying tview.Table.
func (v *TableView[T]) Table() *tview.Table {
	return v.table
}

// SetItems replaces the backing items and re-renders the table.
// The input slice is copied so callers may reuse or mutate it safely.
func (v *TableView[T]) SetItems(items []T) {
	v.mu.Lock()
	v.items = slices.Clone(items)
	v.mu.Unlock()
	v.Render()
}

// SetFilter parses raw into a Filter and re-renders the table.
func (v *TableView[T]) SetFilter(raw string) {
	v.mu.Lock()
	v.filter = model1.ParseFilter(raw)
	v.mu.Unlock()
	v.Render()
}

// Filter returns the currently active parsed Filter.
func (v *TableView[T]) Filter() model1.Filter {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.filter
}

// ItemCount returns the number of currently visible rows after filtering.
func (v *TableView[T]) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.visible)
}

// VisibleItems returns a copy of the currently visible items in display order.
func (v *TableView[T]) VisibleItems() []T {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.visible)
}

// SortState returns the current sort column header and direction.
func (v *TableView[T]) SortState() (col string, asc bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.sortCol, v.sortAsc
}

// ToggleSort switches sorting to header, or flips direction if already active.
func (v *TableView[T]) ToggleSort(header string) {
	v.mu.Lock()
	if v.sortCol == header {
		v.sortAsc = !v.sortAsc
	} else {
		v.sortCol = header
		v.sortAsc = false
	}
	v.mu.Unlock()
	v.Render()
}

// ToggleMark toggles the multi-select mark for key and re-renders.
func (v *TableView[T]) ToggleMark(key string) {
	if key == "" {
		return
	}
	v.mu.Lock()
	if _, ok := v.marks[key]; ok {
		delete(v.marks, key)
	} else {
		v.marks[key] = struct{}{}
	}
	v.mu.Unlock()
	v.Render()
}

// ClearMarks removes all multi-select marks and re-renders.
func (v *TableView[T]) ClearMarks() {
	v.mu.Lock()
	if len(v.marks) == 0 {
		v.mu.Unlock()
		return
	}
	clear(v.marks)
	v.mu.Unlock()
	v.Render()
}

// IsMarked reports whether key is currently marked.
func (v *TableView[T]) IsMarked(key string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, ok := v.marks[key]
	return ok
}

// MarkedCount returns the number of currently marked keys.
func (v *TableView[T]) MarkedCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.marks)
}

// SelectedItem returns the item under the table cursor, if any.
func (v *TableView[T]) SelectedItem() (T, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	if row < 1 || row-1 >= len(v.visible) {
		var zero T
		return zero, false
	}
	return v.visible[row-1], true
}

// SelectedItems returns all marked visible items in display order. If no
// visible items are marked, it returns the single item under the cursor (if
// any). Returns nil when nothing is marked or selected.
func (v *TableView[T]) SelectedItems() []T {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()

	if len(v.marks) > 0 && v.spec.Key != nil {
		var out []T
		for _, item := range v.visible {
			if _, ok := v.marks[v.spec.Key(item)]; ok {
				out = append(out, item)
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if row < 1 || row-1 >= len(v.visible) {
		return nil
	}
	return []T{v.visible[row-1]}
}

// SelectedTarget extracts a client.Target from the cursor item using spec.Target.
func (v *TableView[T]) SelectedTarget() (client.Target, bool) {
	if v.spec.Target == nil {
		return client.Target{}, false
	}
	item, ok := v.SelectedItem()
	if !ok {
		return client.Target{}, false
	}
	return v.spec.Target(item)
}

// SelectedTargets extracts client.Targets from SelectedItems using spec.Target,
// skipping any item for which spec.Target returns false.
func (v *TableView[T]) SelectedTargets() []client.Target {
	if v.spec.Target == nil {
		return nil
	}
	items := v.SelectedItems()
	if len(items) == 0 {
		return nil
	}
	targets := make([]client.Target, 0, len(items))
	for _, item := range items {
		if t, ok := v.spec.Target(item); ok {
			targets = append(targets, t)
		}
	}
	return targets
}

// Render filters, sorts, and redraws the tview.Table while preserving cursor
// selection by row identity.
func (v *TableView[T]) Render() {
	prevRow, _ := v.table.GetSelection()

	v.mu.Lock()
	var prevKey string
	hasPrevKey := false
	if v.spec.Key != nil && prevRow >= 1 && prevRow-1 < len(v.visible) {
		prevKey = v.spec.Key(v.visible[prevRow-1])
		hasPrevKey = prevKey != ""
	}

	filtered := make([]T, 0, len(v.items))
	for _, item := range v.items {
		if !v.filter.Empty() && v.spec.FilterFields != nil {
			if !v.filter.Match(v.spec.FilterFields(item)...) {
				continue
			}
		}
		filtered = append(filtered, item)
	}

	if v.sortCol != "" {
		if col, ok := v.columnByHeader(v.sortCol); ok && col.Compare != nil {
			asc := v.sortAsc
			slices.SortStableFunc(filtered, func(a, b T) int {
				cmp := col.Compare(a, b)
				if !asc {
					return -cmp
				}
				return cmp
			})
		}
	}

	v.visible = filtered
	visible := v.visible
	sortCol := v.sortCol
	sortAsc := v.sortAsc
	marks := make(map[string]struct{}, len(v.marks))
	for k := range v.marks {
		marks[k] = struct{}{}
	}
	v.mu.Unlock()

	v.table.Clear()

	// Header row (row 0)
	for c, col := range v.spec.Columns {
		header := col.Header
		if sortCol != "" && col.Header == sortCol {
			if sortAsc {
				header += " ▲"
			} else {
				header += " ▼"
			}
		}
		cell := tview.NewTableCell(header).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false).
			SetAlign(col.Align)
		if col.Expansion > 0 {
			cell.SetExpansion(col.Expansion)
		}
		v.table.SetCell(0, c, cell)
	}

	if len(visible) == 0 {
		if v.spec.EmptyText != "" {
			noteRow(v.table, v.spec.EmptyText)
		}
		return
	}

	// Data rows (1..len(visible))
	for i, item := range visible {
		row := i + 1
		marked := false
		if v.spec.Key != nil {
			_, marked = marks[v.spec.Key(item)]
		}
		for c, col := range v.spec.Columns {
			var cell *tview.TableCell
			switch {
			case col.Cell != nil:
				cell = col.Cell(item)
			case col.Text != nil:
				cell = tview.NewTableCell(col.Text(item)).SetTextColor(theme.ColorFg)
			default:
				cell = tview.NewTableCell("")
			}
			if cell == nil {
				cell = tview.NewTableCell("")
			}
			if col.Align != 0 {
				cell.SetAlign(col.Align)
			}
			if col.Expansion > 0 {
				cell.SetExpansion(col.Expansion)
			}
			if col.MaxWidth > 0 {
				cell.SetMaxWidth(col.MaxWidth)
			}
			if marked {
				cell.SetBackgroundColor(theme.ColorHeaderBg)
				if c == 0 {
					cell.SetText("● " + cell.Text)
				}
			}
			v.table.SetCell(row, c, cell)
		}
	}

	// Restore selection by identity (or clamp to previous row).
	targetRow := ui.RestoreRow(prevRow, hasPrevKey, prevKey, len(visible), func(i int) string {
		if v.spec.Key == nil {
			return ""
		}
		return v.spec.Key(visible[i])
	})
	if targetRow > 0 {
		v.table.Select(targetRow, 0)
	} else {
		v.table.Select(1, 0)
	}
}

func (v *TableView[T]) columnByHeader(header string) (TableColumn[T], bool) {
	for _, col := range v.spec.Columns {
		if col.Header == header {
			return col, true
		}
	}
	return TableColumn[T]{}, false
}

func (v *TableView[T]) handleKey(event *tcell.EventKey) *tcell.EventKey {
	if event == nil {
		return nil
	}

	// Multi-select: Space toggles mark on current row and advances cursor.
	if event.Key() == tcell.KeyRune && event.Rune() == ' ' && v.spec.Key != nil {
		if item, ok := v.SelectedItem(); ok {
			key := v.spec.Key(item)
			row, _ := v.table.GetSelection()
			v.ToggleMark(key)
			if row+1 < v.table.GetRowCount() {
				v.table.Select(row+1, 0)
			}
		}
		return nil
	}

	// Multi-select: Ctrl-A clears all marks.
	if event.Key() == tcell.KeyCtrlA {
		v.ClearMarks()
		return nil
	}

	// Multi-select: Esc clears marks when any exist; otherwise passes through
	// so the app's view stack can pop.
	if event.Key() == tcell.KeyEsc && v.MarkedCount() > 0 {
		v.ClearMarks()
		return nil
	}

	// Sort keys: Shift+<letter>. Terminals and newer tcell versions often deliver
	// Shift+<letter> as an uppercase rune with ModShift cleared, so accept both.
	if event.Key() == tcell.KeyRune && (event.Modifiers()&tcell.ModShift != 0 || unicode.IsUpper(event.Rune())) {
		r := unicode.ToUpper(event.Rune())
		for _, col := range v.spec.Columns {
			if col.SortKey != 0 && unicode.ToUpper(col.SortKey) == r {
				v.ToggleSort(col.Header)
				return nil
			}
		}
	}

	if v.spec.OnKey != nil {
		return v.spec.OnKey(event)
	}
	return event
}
