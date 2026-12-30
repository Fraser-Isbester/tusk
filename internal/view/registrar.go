package view

import (
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/rules"
)

// viewer is one resource view as the App registers it: the name it goes by,
// how it is built over the session, and what Enter does in it.
type viewer struct {
	// name is the view's key in App.viewMap and the name of its page. The tab
	// bar, the key hints, the colon-commands and the parents of the detail
	// pages all go by it, so a name is behavior and not a label.
	name string
	// build constructs the view over the session a is bound to and hands it
	// what it shares with the App. It only constructs: nothing is started or
	// fetched, so it also runs on an App that has no session, as a spec does.
	build func(a *App) View
	// wire sets what Enter does in v, and any key the App handles for the
	// view. It is nil for a view whose rows open nothing. v is whatever
	// App.viewMap holds under name, so wire asserts its type and does nothing
	// for another one (a spec wraps a view) or for none.
	wire func(a *App, v View)
}

// viewers lists the resource views. registerViews builds every entry and
// wireNavigation wires it, each time a session is bound.
//
// A view added here also needs its tab in App.viewOrder and its command in
// cmd.NewRegistry. The order of the entries means nothing: the tabs follow
// viewOrder.
//
// A handler that wire installs reads the session's parts (a.db, a.engine,
// a.killer) when its key is pressed, never while wiring: the engine can appear
// after the views are built (recompileAndSwap), and a copy taken here would
// stay nil.
//
// The list comes from a function and not from a package variable because its
// entries call into the App: a variable would be an initialization cycle the
// day one of those calls led back to registerViews.
func viewers() []viewer {
	return []viewer{
		{
			name: "queries",
			build: func(a *App) View {
				v := NewQueriesView(a.db, a.display)
				v.SetNotify(a.notify)
				v.SetKiller(a.killer)
				if a.engine != nil {
					v.SetEngine(a.engine)
				}
				return v
			},
			// Enter opens the query. Its page gets no query history: the
			// statements of a transaction are for the transaction's page.
			wire: func(a *App, v View) {
				if qv, ok := v.(*Queries); ok {
					qv.Table().SetSelectedFunc(func(row, col int) {
						if q, ok := qv.SelectedQuery(); ok {
							detail := NewQueryDetailView(q, a.db, a.display, nil, a.ui, a.engine, a.killer, a.showDetail)
							a.showDetail("query-detail", detail)
						}
					})
				}
			},
		},
		{
			name: "transactions",
			build: func(a *App) View {
				v := NewTransactionsView(a.db, a.display)
				v.SetNotify(a.notify)
				v.SetKiller(a.killer)
				v.SetQueryHistory(a.queryHistory)
				if a.engine != nil {
					v.SetEngine(a.engine)
				}
				return v
			},
			wire: func(a *App, v View) {
				if tv, ok := v.(*Transactions); ok {
					tv.Table().SetSelectedFunc(func(row, col int) {
						if t, ok := tv.SelectedTransaction(); ok {
							detail := NewTransactionDetailView(t, a.db, a.display, a.queryHistory, a.ui, a.engine, a.killer, a.showDetail)
							a.showDetail("txn-detail", detail)
						}
					})
				}
			},
		},
		{
			name: "sessions",
			build: func(a *App) View {
				v := NewConnectionsView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
			// Enter shows the queries of that user.
			wire: func(a *App, v View) {
				if cv, ok := v.(*Connections); ok {
					cv.Table().SetSelectedFunc(func(row, col int) {
						if user, ok := cv.SelectedUser(); ok {
							a.switchView("queries")
							a.applyFilter(user)
						}
					})
				}
			},
		},
		{
			name: "tables",
			build: func(a *App) View {
				v := NewTablesView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
			wire: func(a *App, v View) {
				if tv, ok := v.(*Tables); ok {
					tv.Table().SetSelectedFunc(func(row, col int) {
						if t, ok := tv.SelectedTable(); ok {
							detail := NewTableDetailView(t.Schema, t.Name, a.db, a.ui)
							a.showDetail("table-detail", detail)
						}
					})
				}
			},
		},
		{
			name: "locks",
			build: func(a *App) View {
				v := NewLocksView(a.db, a.display)
				v.SetNotify(a.notify)
				v.SetKiller(a.killer)
				return v
			},
			wire: func(a *App, v View) {
				if lv, ok := v.(*Locks); ok {
					lv.Table().SetSelectedFunc(func(row, col int) {
						if l, ok := lv.SelectedLock(); ok {
							detail := NewLockDetailView(l, a.killer)
							a.showDetail("lock-detail", detail)
						}
					})
				}
			},
		},
		{
			name: "blocking",
			build: func(a *App) View {
				return NewBlockingView(a.display)
			},
			// Enter opens the session's own detail. A waiter opens the lock that
			// holds it up (it shows both statements); a root opens its
			// transaction, or its query when it has none. No kill keys here.
			wire: func(a *App, v View) {
				if bv, ok := v.(*Blocking); ok {
					bv.SetOnSelect(func(t BlockingTarget) {
						switch {
						case t.Node.Link != nil:
							a.showDetail("lock-detail", NewLockDetailView(*t.Node.Link, a.killer))
						case t.Txn != nil:
							a.showDetail("txn-detail", NewTransactionDetailView(*t.Txn, a.db, a.display, a.queryHistory, a.ui, a.engine, a.killer, a.showDetail))
						case t.Query != nil:
							a.showDetail("query-detail", NewQueryDetailView(*t.Query, a.db, a.display, nil, a.ui, a.engine, a.killer, a.showDetail))
						}
					})
				}
			},
		},
		{
			name: "indexes",
			build: func(a *App) View {
				v := NewIndexesView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
		},
		{
			name: "slow",
			build: func(a *App) View {
				v := NewSlowQueriesView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
			wire: func(a *App, v View) {
				if sv, ok := v.(*SlowQueries); ok {
					sv.Table().SetSelectedFunc(func(row, col int) {
						if q, ok := sv.SelectedQuery(); ok {
							a.showDetail("slow-detail", NewSlowQueryDetailView(q, a.ui, time.Now()))
						}
					})
				}
			},
		},
		{
			name: "databases",
			build: func(a *App) View {
				v := NewDatabasesView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
			// Enter shows the queries of that database. It only filters; nothing
			// is changed.
			wire: func(a *App, v View) {
				if dv, ok := v.(*Databases); ok {
					dv.Table().SetSelectedFunc(func(row, col int) {
						if name, ok := dv.SelectedDatabase(); ok {
							a.switchView("queries")
							a.applyFilter(name)
						}
					})
				}
			},
		},
		{
			name: "roles",
			build: func(a *App) View {
				v := NewRolesView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
			// Enter shows the queries of that role. It only filters; nothing is
			// changed.
			wire: func(a *App, v View) {
				if rv, ok := v.(*Roles); ok {
					rv.Table().SetSelectedFunc(func(row, col int) {
						if name, ok := rv.SelectedRole(); ok {
							a.switchView("queries")
							a.applyFilter(name)
						}
					})
				}
			},
		},
		{
			name: "replication",
			build: func(a *App) View {
				v := NewReplicationView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
		},
		{
			name: "maintenance",
			build: func(a *App) View {
				v := NewMaintenanceView(a.db, a.refresher)
				v.SetHealth(a.health)
				return v
			},
			// Enter on a table opens the page the tables view opens, under a
			// name of its own: parentView goes by the maintenance- prefix, so the
			// tab bar keeps this view's tab lit.
			wire: func(a *App, v View) {
				if mv, ok := v.(*Maintenance); ok {
					mv.OnSelectTable(func(schema, name string) {
						a.showDetail("maintenance-table-detail", NewTableDetailView(schema, name, a.db, a.ui))
					})
				}
			},
		},
		{
			name: "rules",
			build: func(a *App) View {
				return NewRulesView(a.engine, a.refresher)
			},
			// Enter shows the violations of that rule; n, e, d and space manage
			// the rules. Those keys are handled here and not in the view because
			// what they do (the rule form, the delete confirmation, saving the
			// profile's rules) is the App's. SetInputCapture replaces whatever
			// capture the table had, so the rules view must not install its own.
			wire: func(a *App, v View) {
				if rv, ok := v.(*Rules); ok {
					rv.Table().SetSelectedFunc(func(_, _ int) {
						if name, ok := rv.SelectedRule(); ok {
							a.switchView("violations")
							a.applyFilter(name)
						}
					})
					rv.Table().SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
						if evt.Key() != tcell.KeyRune {
							return evt
						}
						switch evt.Rune() {
						case 'n':
							a.showRuleForm(nil)
							return nil
						case 'e':
							if r, ok := a.selectedRuleConfig(rv); ok {
								a.showRuleForm(&r)
							}
							return nil
						case 'd':
							if name, ok := rv.SelectedRule(); ok {
								a.showDeleteConfirm(name)
							}
							return nil
						case ' ':
							if name, ok := rv.SelectedRule(); ok {
								a.toggleRule(name)
							}
							return nil
						}
						return evt
					})
				}
			},
		},
		{
			name: "violations",
			build: func(a *App) View {
				return NewViolationsView(a.engine, a.refresher)
			},
			// Enter opens the detail of what broke the rule: a query, a
			// transaction or a lock. showViolationDetail tells them apart, so no
			// page is named here.
			wire: func(a *App, v View) {
				if vv, ok := v.(*Violations); ok {
					vv.SetOnSelect(func(viol rules.Violation) { a.showViolationDetail(viol) })
				}
			},
		},
	}
}
