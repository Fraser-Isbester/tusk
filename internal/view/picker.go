package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/view/cmd"
)

const (
	profilePickerPage  = "profile-picker-detail"
	databasePickerPage = "database-picker-detail"
	listDatabasesWait  = 5 * time.Second
)

// pickerRow is one choice in a picker. Detail is where it connects, built by
// config.Profile.Endpoint, so it never carries credentials.
type pickerRow struct {
	Name    string
	Detail  string
	Current bool
}

// runCommand executes a command-bar line.
func (a *App) runCommand(text string) {
	parsed := a.registry.Parse(text)
	switch parsed.Kind {
	case cmd.KindView:
		a.switchView(parsed.View)
	case cmd.KindProfile:
		if parsed.Arg == "" {
			a.showProfilePicker()
		} else {
			a.switchProfile(parsed.Arg)
		}
	case cmd.KindDatabase:
		if parsed.Arg == "" {
			a.showDatabasePicker()
		} else {
			a.switchDatabase(parsed.Arg)
		}
	}
}

// showProfilePicker lists the configured profiles, the current one marked.
func (a *App) showProfilePicker() {
	if a.sess.Demo {
		a.showMessage("Not available", "Switching profiles is not available in demo mode.")
		return
	}
	if a.config == nil || len(a.config.Profiles) == 0 {
		a.showMessage("No profiles", "No profiles are configured.\nAdd some to ~/.config/tusk/config.yaml.")
		return
	}
	var rows []pickerRow
	for _, name := range a.config.ProfileNames() {
		rows = append(rows, pickerRow{Name: name, Detail: a.config.Profiles[name].Endpoint(), Current: name == a.profile})
	}
	a.showPicker(profilePickerPage, " Profiles ", rows, a.switchProfile)
}

// showDatabasePicker lists the databases on the current server. The list is
// read in the background; the picker opens when it arrives.
func (a *App) showDatabasePicker() {
	if a.sess.Demo {
		a.showMessage("Not available", "Switching databases is not available in demo mode.")
		return
	}
	a.flashStatus("listing databases…", flashWarn)
	sess := a.sess
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), listDatabasesWait)
		defer cancel()
		names, err := sess.Source.ListDatabases(ctx)
		a.ui.QueueUpdateDraw(func() {
			if a.sess != sess {
				return // switched meanwhile
			}
			if err != nil {
				a.showMessage("Could not list databases", health.Classify(err).Message)
				return
			}
			a.setDBNames(names)
			var rows []pickerRow
			for _, n := range names {
				rows = append(rows, pickerRow{Name: n, Current: n == sess.Database})
			}
			a.showPicker(databasePickerPage, " Databases ", rows, a.switchDatabase)
		})
	}()
}

func (a *App) setDBNames(names []string) {
	a.mu.Lock()
	a.dbNames = names
	a.mu.Unlock()
}

func (a *App) cachedDBNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dbNames
}

// showPicker shows rows in a centered table; Enter on a row closes the picker
// and calls choose with its name, Esc closes it.
func (a *App) showPicker(page, title string, rows []pickerRow, choose func(name string)) {
	table := tview.NewTable().SetSelectable(true, false).SetSelectedStyle(theme.SelectedStyle)
	table.SetBackgroundColor(tcell.ColorDefault)
	table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetTitle(title+"— Enter switches, Esc closes ").
		SetTitleColor(theme.ColorLogo).SetBorderPadding(0, 0, 1, 1)

	width := len(title) + 45
	current := 0
	for i, r := range rows {
		mark := " "
		if r.Current {
			mark, current = "●", i
		}
		table.SetCell(i, 0, tview.NewTableCell(mark).SetTextColor(tcell.NewRGBColor(0x00, 0xD7, 0x00)))
		table.SetCell(i, 1, tview.NewTableCell(r.Name).SetTextColor(tcell.ColorWhite).SetExpansion(1))
		table.SetCell(i, 2, tview.NewTableCell(r.Detail).SetTextColor(tcell.NewRGBColor(0x80, 0x80, 0x80)))
		width = max(width, 8+len(r.Name)+len(r.Detail))
	}
	table.Select(current, 0)
	table.SetSelectedFunc(func(row, _ int) {
		if row < 0 || row >= len(rows) {
			return
		}
		name := rows[row].Name
		a.popDetail(page)
		choose(name)
	})
	table.SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
		if evt.Key() == tcell.KeyRune {
			switch evt.Rune() {
			case 'j':
				return tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone)
			case 'k':
				return tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModNone)
			}
		}
		return evt
	})

	modal := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().
			AddItem(nil, 0, 1, false).
			AddItem(table, min(width, 100), 0, true).
			AddItem(nil, 0, 1, false),
			min(len(rows)+2, 22), 0, true).
		AddItem(nil, 0, 1, false)
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail(page, modal)
	a.app.SetFocus(table)
}

// prepareCompletion completes profile and database names in the command bar:
// ":profile pr" and ":db or" offer the matching names. Other commands get no
// list, so Enter still submits them at once. An argument that already is a
// whole name offers nothing, so Enter submits it.
func (a *App) prepareCompletion() {
	a.cmdPrompt.SetAutocompleteFunc(a.completions)
}

// completions is the autocomplete list for the command bar text.
func (a *App) completions(text string) []string {
	{
		fields := strings.Fields(text)
		if len(fields) == 0 || (len(fields) < 2 && !strings.HasSuffix(text, " ")) {
			return nil
		}
		prefix := ""
		if len(fields) > 1 {
			prefix = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), fields[0]))
		}
		var names []string
		switch a.registry.Parse(fields[0]).Kind {
		case cmd.KindProfile:
			names = a.config.ProfileNames()
		case cmd.KindDatabase:
			names = a.cachedDBNames()
			if names == nil {
				a.loadDBNames()
			}
		default:
			return nil
		}
		var out []string
		for _, n := range names {
			if n == prefix {
				return nil
			}
			if cmd.MatchesPrefix(n, prefix) {
				out = append(out, fmt.Sprintf("%s %s", fields[0], n))
			}
		}
		return out
	}
}

// loadDBNames fetches the database names for completion in the background and
// refreshes the open list when they arrive.
func (a *App) loadDBNames() {
	sess := a.sess
	a.mu.Lock()
	tried := a.dbTried
	a.dbTried = true
	a.mu.Unlock()
	if sess.Demo || tried {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), listDatabasesWait)
		defer cancel()
		names, err := sess.Source.ListDatabases(ctx)
		if err != nil || len(names) == 0 {
			return
		}
		a.ui.QueueUpdateDraw(func() {
			if a.sess != sess {
				return
			}
			a.setDBNames(names)
			if a.promptActive {
				a.cmdPrompt.Autocomplete()
			}
		})
	}()
}
