package view

import (
	"context"

	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Rules is the configured rules view. It installs no keys of its own: the App
// puts the rule editing keys and Enter on its table.
type Rules struct {
	*Browser[rules.Rule]
	src *dao.Rules
}

// NewRulesView creates a new Rules view.
func NewRulesView(engine *rules.Engine, clock watch.Clock) *Rules {
	src := dao.NewRules(engine)
	v := &Rules{
		Browser: newLiveBrowser(src, clock, ui.RestoreIndexOrFirst, func() render.Renderer[rules.Rule] {
			// The violations as they are at this paint, read once for all rows.
			r := render.Rules{}
			if e := src.Engine(); e != nil {
				r.Violated, r.Recent = e.ViolatedPIDs(), e.RecentViolations()
			}
			return r
		}),
		src: src,
	}
	v.notes = func(c NoteContext) []model1.Note {
		switch {
		case src.Engine() == nil:
			return dimNote("No rules engine configured")
		case c.Rows == 0:
			return dimNote("No rules configured — add rules to your profile in ~/.config/tusk/config.yaml")
		}
		return nil
	}
	return v
}

// SetEngine attaches (or replaces) the rules engine this view renders from.
// Used when the engine is created lazily after the first rule is added.
func (v *Rules) SetEngine(e *rules.Engine) {
	// Under the browser's lock, as a paint is: a paint reads the engine more
	// than once and must find the same one each time.
	v.mu.Lock()
	defer v.mu.Unlock()
	v.src.SetEngine(e)
}

// ItemCount returns the number of configured rules.
func (v *Rules) ItemCount() int { return len(v.configured()) }

// SelectedRule returns the rule name at the currently selected row.
func (v *Rules) SelectedRule() (string, bool) {
	row, _ := v.table.GetSelection()
	configured := v.configured()
	idx := row - 1
	if idx < 0 || idx >= len(configured) {
		return "", false
	}
	return configured[idx].Name, true
}

// SetFilter is a no-op for the rules view.
func (v *Rules) SetFilter(_ string) {}

// configured returns the rules as the engine holds them now, not as they were
// last painted: the tab count is read before the first paint, and an edit
// changes the engine a tick before it changes the table.
func (v *Rules) configured() []rules.Rule {
	configured, _ := v.src.List(context.Background())
	return configured
}

// dimNote is the one line a rules or violations table shows when it has
// nothing to list. It is as dim as an expression and, unlike mutedNote, takes
// none of the table's spare width.
func dimNote(text string) []model1.Note {
	return []model1.Note{{Text: text, Color: theme.ColorDim}}
}
