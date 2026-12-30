package ui

import (
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

const (
	staleTag = "[#FF5F5F::b] STALE [-::-]"
	errorTag = "[#FF5F5F::b] ERROR [-::-]"
)

// Decorate puts a failed fetch on t's border: a single-line title naming the
// problem (and, for stale rows, when they were last good) and a red border.
// A healthy table gets its plain title and border back, which is how recovery
// clears the marks.
func Decorate(t *tview.Table, st model1.Status) {
	t.SetTitleAlign(tview.AlignLeft)
	if st.Err == nil {
		t.SetTitle("")
		t.SetBorderColor(theme.ColorBorder)
		return
	}
	msg := tview.Escape(health.Classify(st.Err).Message)
	title := errorTag + " " + msg + " "
	if st.Stale() {
		title = staleTag + " last good " + st.LastGood.Format("15:04:05") + " [#FF5F5F]" + msg + "[-] "
	}
	t.SetTitle(title)
	t.SetBorderColor(theme.ColorRed)
}

// Placeholder is the note for a table whose fetch failed before any ever
// succeeded, so that it is not just a header over nothing.
func Placeholder(st model1.Status) (model1.Note, bool) {
	if st.Err == nil || st.Loaded() {
		return model1.Note{}, false
	}
	return model1.Note{
		Text:   "Cannot load: " + tview.Escape(health.Classify(st.Err).Message),
		Color:  theme.ColorRed,
		Expand: true,
	}, true
}

// NoteRow fills the first body row of t with a note.
func NoteRow(t *tview.Table, n model1.Note) {
	cell := tview.NewTableCell(n.Text).SetTextColor(n.Color).SetSelectable(false)
	if n.Expand {
		cell.SetExpansion(1)
	}
	t.SetCell(1, 0, cell)
}
