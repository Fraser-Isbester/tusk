package view

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Violations is the violation history view.
type Violations struct {
	*Browser[rules.Violation]
	src      *dao.Violations
	onSelect func(rules.Violation)
}

// NewViolationsView creates a new Violations view.
func NewViolationsView(engine *rules.Engine, clock watch.Clock) *Violations {
	src := dao.NewViolations(engine)
	v := &Violations{
		Browser: newLiveBrowser(src, clock, ui.RestoreIndex,
			func() render.Renderer[rules.Violation] { return render.Violations{} }),
		src: src,
	}
	v.match = matchRuleName
	v.notes = func(c NoteContext) []model1.Note {
		switch {
		case src.Engine() == nil:
			return dimNote("No rules engine configured")
		case c.Rows > 0:
			return nil
		case c.Filter != "":
			return dimNote(fmt.Sprintf("No violations for %q", c.Filter))
		}
		return dimNote("No violations recorded")
	}
	return v
}

// SetEngine attaches (or replaces) the rules engine this view renders from.
// Used when the engine is created lazily after the first rule is added.
func (v *Violations) SetEngine(e *rules.Engine) {
	// Under the browser's lock, as a paint is: a paint reads the engine more
	// than once and must find the same one each time.
	v.mu.Lock()
	defer v.mu.Unlock()
	v.src.SetEngine(e)
}

// ItemCount returns the number of recent violations. It asks the engine, so
// it counts what no paint has shown yet and what the filter hides.
func (v *Violations) ItemCount() int {
	recent, _ := v.src.List(context.Background())
	return len(recent)
}

// SetOnSelect sets a callback invoked when Enter is pressed on a violation row.
func (v *Violations) SetOnSelect(fn func(rules.Violation)) {
	v.onSelect = fn
	v.table.SetSelectedFunc(func(row, col int) {
		if viol, ok := v.SelectedViolation(); ok && v.onSelect != nil {
			v.onSelect(viol)
		}
	})
}

// SelectedViolation returns the violation at the currently selected row.
func (v *Violations) SelectedViolation() (rules.Violation, bool) { return v.Selected() }

// SetFilter filters violations by rule name (substring match). It does not
// repaint: the table follows at its next tick.
func (v *Violations) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
}

// matchRuleName is the violations filter: the text is a rule's name, or part
// of one, and is looked for as it stands, in any case, in what a row gives to
// match (render.Violations gives the rule name). None of the usual filter
// syntax applies, so a name can hold "!" or "/" and still be found.
func matchRuleName(filter string) func(row *model1.Row) bool {
	if filter == "" {
		return func(*model1.Row) bool { return true }
	}
	want := strings.ToLower(filter)
	return func(row *model1.Row) bool {
		return slices.ContainsFunc(row.Match, func(name string) bool {
			return strings.Contains(strings.ToLower(name), want)
		})
	}
}
