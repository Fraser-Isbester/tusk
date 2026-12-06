package views

import "github.com/rivo/tview"

// UI is the part of the application a view's goroutines may touch: handing a
// function to the event loop, and moving focus. *tview.Application satisfies
// it, and so does the App's own wrapper, which refuses new hand-offs once the
// application starts quitting (see tui.poster): a QueueUpdate that is still
// waiting when the event loop ends would otherwise never return.
type UI interface {
	QueueUpdate(f func()) *tview.Application
	QueueUpdateDraw(f func()) *tview.Application
	SetFocus(p tview.Primitive) *tview.Application
	GetFocus() tview.Primitive
}

var _ UI = (*tview.Application)(nil)
