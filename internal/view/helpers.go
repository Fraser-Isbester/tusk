package view

import (
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
)

// ReadOnlyMessage is shown instead of attempting a cancel or terminate when the
// profile is read-only. The db layer refuses the signal regardless; this is
// what the user sees.
const ReadOnlyMessage = "profile is read-only: cancel and terminate are disabled"

// mutedNote is a note in the grey of text that explains rather than reports.
func mutedNote(text string) model1.Note {
	return model1.Note{Text: text, Color: render.ColorMuted, Expand: true}
}

// noteRow fills the first body row with a muted, unselectable message.
func noteRow(t *tview.Table, text string) { ui.NoteRow(t, mutedNote(text)) }
