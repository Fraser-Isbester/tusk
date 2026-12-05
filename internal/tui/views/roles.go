package views

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// Roles is the roles view.
type Roles struct {
	table      *tview.Table
	db         db.Source
	fetch      func(context.Context) ([]db.RoleInfo, error)
	roles      []db.RoleInfo
	shown      []db.RoleInfo // rows on screen: roles through the filter
	filterText string
	status     fetchStatus
	health     health.Reporter
	mu         sync.Mutex
	ticker     *refresh.Ticker
	clock      refresh.Clock
	done       chan struct{}
}

// NewRolesView creates a new Roles view.
func NewRolesView(database db.Source, clock refresh.Clock) *Roles {
	v := &Roles{
		table: tview.NewTable().
			SetSelectable(true, false).
			SetFixed(1, 0).
			SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		clock:  clock,
		fetch:  database.GetRoles,
		health: health.Discard,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return v
}

// Table returns the underlying tview.Table.
func (v *Roles) Table() *tview.Table { return v.table }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *Roles) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// ItemCount returns the number of roles.
func (v *Roles) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.roles)
}

// Start begins the background refresh loop.
func (v *Roles) Start(app *tview.Application) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(10 * time.Second)
	v.done, v.ticker = done, ticker
	go func() {
		v.refresh()
		app.QueueUpdateDraw(func() { v.render() })
		for {
			select {
			case <-ticker.C:
				v.refresh()
				app.QueueUpdateDraw(func() { v.render() })
			case <-done:
				return
			}
		}
	}()
}

// Stop stops the background refresh loop.
func (v *Roles) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// SelectedRole returns the role name at the currently selected row.
func (v *Roles) SelectedRole() (string, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	if row < 1 || row > len(v.shown) {
		return "", false
	}
	return v.shown[row-1].Name, true
}

// SetFetch replaces the row source, for specs that run the view without a
// database. Call it before Start.
func (v *Roles) SetFetch(f func(context.Context) ([]db.RoleInfo, error)) { v.fetch = f }

// Load replaces the rows as a successful fetch would and redraws. It lets a
// caller that already holds the rows (and the specs) fill the view without a
// database; call it on the UI goroutine.
func (v *Roles) Load(rows []db.RoleInfo) {
	v.mu.Lock()
	v.roles = rows
	v.status.succeeded(time.Now())
	v.mu.Unlock()
	v.render()
}

// SetFilter sets the filter text for searching across all columns.
func (v *Roles) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

func (v *Roles) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	v.health.Report("roles", err)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.status.failed(err)
		return
	}
	v.roles = data
	v.status.succeeded(time.Now())
}

func (v *Roles) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	selectedRow, _ := v.table.GetSelection()
	var prevKey string
	if selectedRow >= 1 && selectedRow <= len(v.shown) {
		prevKey = v.shown[selectedRow-1].Name
	}

	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"NAME", "SUPERUSER", "CREATE ROLE", "CREATE DB", "LOGIN", "CONN LIMIT"}
	for i, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if i == 0 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, i, cell)
	}

	v.status.placeholder(v.table)

	v.shown = v.shown[:0]
	var keys []string
	row := 1
	for _, r := range v.roles {
		color := theme.ColorFg

		connLimit := fmt.Sprintf("%d", r.ConnLimit)
		if r.ConnLimit == -1 {
			connLimit = "unlimited"
		}

		superuser := boolIcon(r.IsSuperuser)
		createrole := boolIcon(r.CanCreateRole)
		createdb := boolIcon(r.CanCreateDB)
		login := boolIcon(r.CanLogin)

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{r.Name, superuser, createrole, createdb, login, connLimit} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		v.table.SetCell(row, 0, tview.NewTableCell(escapeTags(r.Name)).SetTextColor(color).SetExpansion(1))
		v.table.SetCell(row, 1, tview.NewTableCell(superuser).SetTextColor(color))
		v.table.SetCell(row, 2, tview.NewTableCell(createrole).SetTextColor(color))
		v.table.SetCell(row, 3, tview.NewTableCell(createdb).SetTextColor(color))
		v.table.SetCell(row, 4, tview.NewTableCell(login).SetTextColor(color))
		v.table.SetCell(row, 5, tview.NewTableCell(connLimit).SetTextColor(color))
		v.shown = append(v.shown, r)
		keys = append(keys, r.Name)
		row++
	}

	reselect(v.table, selectedRow, prevKey, keys)
}
