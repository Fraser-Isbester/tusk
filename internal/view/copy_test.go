package view

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/watch"
)

const multiLineSQL = "SELECT u.id,\n       u.email\nFROM users u\nWHERE u.id = 42 AND note = '[red]x'   -- keep  spacing"

var _ = Describe("copy payloads", func() {
	var (
		query = client.Query{
			ResourceBase: client.ResourceBase{
				PID: 4242, User: "alice", App: "api", Database: "shop", ClientAddr: "10.1.2.3", State: "active",
				BackendStart: time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC),
			},
			Duration: 90 * time.Second, QueryStart: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC),
			WaitEventType: "Lock", WaitEvent: "relation", BlockedBy: 77, QueryID: -1234567890123,
			QueryText: multiLineSQL + " /*app='orders',route='/checkout'*/",
		}
		txn = client.Transaction{
			ResourceBase: client.ResourceBase{PID: 9, User: "bob", App: "worker", Database: "shop", State: "idle in transaction"},
			XactStart:    time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC), XactDuration: 5 * time.Minute, QueryDuration: 4 * time.Minute,
			QueryText: "UPDATE accounts SET balance = balance - 1 WHERE id = 7", LockCount: 3,
		}
		slow = client.SlowQuery{
			QueryID: 99, Query: "SELECT * FROM t WHERE a = $1 AND b = $2", Database: "shop", User: "alice",
			Calls: 10, TotalTime: 5000, MeanTime: 500, Rows: 100, SharedBlksHit: 90, SharedBlksRead: 10,
		}
	)

	Describe("y: the most useful single thing", func() {
		It("is a query's SQL byte for byte: no formatting, highlighting or truncation", func() {
			p, err := QueryPayload(query, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal(query.QueryText))
			Expect(p.What).To(Equal("SQL"))
			Expect(p.Text).NotTo(ContainSubstring("[:]"), "no tview escaping leaks into the clipboard")
		})

		It("is a transaction's current statement", func() {
			p, err := TransactionPayload(txn, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal(txn.QueryText))
		})

		It("is a statement's full normalized text with its $n placeholders", func() {
			p, err := SlowQueryPayload(slow, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal(slow.Query))
		})

		It("is not offered when there is no text", func() {
			_, err := QueryPayload(client.Query{}, false)
			Expect(err).To(HaveOccurred())
			_, err = TransactionPayload(client.Transaction{QueryText: "   "}, false)
			Expect(err).To(HaveOccurred())
		})

		It("explains a statement the server withheld instead of copying the placeholder", func() {
			_, err := SlowQueryPayload(client.SlowQuery{Query: client.InsufficientPrivilegeText}, false)
			Expect(err).To(MatchError(ContainSubstring("pg_read_all_stats")))
			_, err = SlowQueryPayload(client.SlowQuery{Query: client.InsufficientPrivilegeText}, true)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("Y: the whole thing as Key: value lines", func() {
		It("covers a query, with the SQL last and indented under its key", func() {
			p, err := QueryPayload(query, true)
			Expect(err).NotTo(HaveOccurred())
			lines := strings.Split(p.Text, "\n")
			Expect(lines[0]).To(Equal("PID: 4242"))
			for _, want := range []string{
				"User: alice", "Application: api", "Database: shop", "Client: 10.1.2.3", "State: active",
				"Wait event: Lock:relation", "Duration: 1m30s", "Query start: 2026-03-01T09:00:00Z",
				"Blocked by: PID 77", "Query ID: -1234567890123", "Tag app: orders", "Tag route: /checkout",
			} {
				Expect(lines).To(ContainElement(want))
			}
			i := lineIndex(lines, "Query:")
			Expect(i).To(BeNumerically(">", 0))
			Expect(lines[i+1]).To(Equal("  SELECT u.id,"))
			Expect(lines[i+3]).To(Equal("  FROM users u"))
			Expect(i+1+strings.Count(multiLineSQL, "\n")+1).To(Equal(len(lines)), "the query is the last field")
		})

		It("omits fields that have no value", func() {
			p, _ := QueryPayload(client.Query{ResourceBase: client.ResourceBase{PID: 1, State: "idle"}, QueryText: "SELECT 1"}, true)
			Expect(p.Text).NotTo(ContainSubstring("Wait event"))
			Expect(p.Text).NotTo(ContainSubstring("Blocked by"))
			Expect(p.Text).NotTo(ContainSubstring("Client"))
			Expect(p.Text).To(ContainSubstring("Query: SELECT 1"))
		})

		It("covers a transaction", func() {
			p, err := TransactionPayload(txn, true)
			Expect(err).NotTo(HaveOccurred())
			for _, want := range []string{"PID: 9", "User: bob", "State: idle in transaction", "Transaction age: 5m0s",
				"Last query age: 4m0s", "Locks held: 3", "Query: " + txn.QueryText} {
				Expect(p.Text).To(ContainSubstring(want))
			}
		})

		It("covers a statement with its counters", func() {
			p, err := SlowQueryPayload(slow, true)
			Expect(err).NotTo(HaveOccurred())
			for _, want := range []string{"Database: shop", "Query ID: 99", "Calls: 10", "Total time: 5.0s", "Mean time: 500ms",
				"Rows per call: 10", "Shared blocks hit: 90", "Hit ratio: 90.0%", "Query: SELECT * FROM t WHERE a = $1 AND b = $2"} {
				Expect(p.Text).To(ContainSubstring(want))
			}
		})

		It("covers both sides of a lock", func() {
			p := LockPayload(client.Lock{
				BlockedPID: 1, BlockingPID: 2, BlockedUser: "a", BlockingUser: "b", LockType: "relation", Mode: "AccessExclusiveLock",
				WaitDuration: 3 * time.Second, BlockedQuery: "SELECT 1", BlockingQuery: "ALTER TABLE t ADD c int",
			})
			for _, want := range []string{"Blocked PID: 1", "Blocking PID: 2", "Blocked query: SELECT 1", "Blocking query: ALTER TABLE t ADD c int", "Wait time: 3.0s"} {
				Expect(p.Text).To(ContainSubstring(want))
			}
		})

		It("masks DSN-shaped passwords, because it is meant to be shared; y does not", func() {
			q := client.Query{ResourceBase: client.ResourceBase{PID: 1}, QueryText: "CREATE SERVER s OPTIONS (host 'h', password=hunter2 user 'u'); -- postgres://app:s3cret@db/x"} //nolint:gosec // G101: a fake credential, the fixture of the masking spec
			rec, _ := QueryPayload(q, true)
			Expect(rec.Text).NotTo(ContainSubstring("hunter2"))
			Expect(rec.Text).NotTo(ContainSubstring("s3cret"))
			raw, _ := QueryPayload(q, false)
			Expect(raw.Text).To(Equal(q.QueryText), "y is the statement exactly as the database has it")
		})
	})

	Describe("detail pages", func() {
		var app *tview.Application

		BeforeEach(func() {
			app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
		})

		It("a transaction detail copies its statement and record", func() {
			d := NewTransactionDetailView(txn, nil, &stubFeed{}, nil, app, nil, nil, nil)
			DeferCleanup(d.Stop)
			y, err := d.CopyPayload(false)
			Expect(err).NotTo(HaveOccurred())
			Expect(y.Text).To(Equal(txn.QueryText))
			Y, _ := d.CopyPayload(true)
			Expect(Y.Text).To(ContainSubstring("Locks held: 3"))
		})

		It("a completed query detail copies its SQL", func() {
			q := query
			q.State = "completed"
			d := NewQueryDetailView(q, nil, &stubFeed{}, nil, app, nil, nil, nil)
			p, err := d.CopyPayload(false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal(q.QueryText))
		})

		It("a slow-query detail copies the statement", func() {
			d := NewSlowQueryDetailView(slow, app, time.Now())
			p, _ := d.CopyPayload(false)
			Expect(p.Text).To(Equal(slow.Query))
			rec, _ := d.CopyPayload(true)
			Expect(rec.Text).To(ContainSubstring("Calls: 10"))
		})

		It("a page without a payload says so", func() {
			_, err := (&DetailView{}).CopyPayload(false)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("list views", func() {
		It("copy the selected query, not the row above or below", func() {
			v := NewQueriesView(&clienttest.Fake{}, nil)
			a, b := activeQuery(1, "a"), activeQuery(2, "b")
			a.QueryText, b.QueryText = "SELECT 'a'", "SELECT 'b'"
			v.update(watch.Snapshot{Queries: []client.Query{a, b}})
			v.render()
			var sel client.Query
			for row := 1; row <= 2; row++ {
				v.table.Select(row, 0)
				sel, _ = v.SelectedQuery()
				p, err := v.CopyPayload(false)
				Expect(err).NotTo(HaveOccurred())
				Expect(p.Text).To(Equal(sel.QueryText))
			}
		})

		It("copy nothing from an empty list", func() {
			v := NewQueriesView(&clienttest.Fake{}, nil)
			v.render()
			_, err := v.CopyPayload(false)
			Expect(err).To(MatchError(ErrNothingSelected))
			tv := NewTransactionsView(&clienttest.Fake{}, nil)
			tv.render()
			_, err = tv.CopyPayload(false)
			Expect(err).To(MatchError(ErrNothingSelected))
		})

		It("copy the selected transaction", func() {
			v := NewTransactionsView(&clienttest.Fake{}, nil)
			v.update(watch.Snapshot{Transactions: []client.Transaction{txn}})
			v.render()
			v.table.Select(1, 0)
			p, err := v.CopyPayload(false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal(txn.QueryText))
		})

		It("copy the selected slow statement, by the rows shown after the filter", func() {
			v := NewSlowQueriesView(&clienttest.Fake{}, nil)
			other := client.SlowQuery{QueryID: 5, Query: "SELECT other", Database: "x", User: "u", Calls: 1}
			v.Load([]client.SlowQuery{other, slow})
			v.SetFilter("$2")
			v.table.Select(1, 0)
			p, err := v.CopyPayload(false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal(slow.Query))
		})
	})

	Describe("TableRow, for views without a better payload", func() {
		newTable := func() *tview.Table {
			t := tview.NewTable().SetSelectable(true, false)
			for c, h := range []string{"NAME", "SIZE", "NOTE"} {
				t.SetCell(0, c, tview.NewTableCell(h).SetSelectable(false))
			}
			return t
		}

		It("copies the selected row with the headers as keys", func() {
			t := newTable()
			t.SetCell(1, 0, tview.NewTableCell("users"))
			t.SetCell(1, 1, tview.NewTableCell("12 MB"))
			t.SetCell(1, 2, tview.NewTableCell("hot"))
			t.SetCell(2, 0, tview.NewTableCell("orders"))
			t.Select(1, 0)
			p, err := TableRow(t)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Text).To(Equal("NAME: users\nSIZE: 12 MB\nNOTE: hot"))
			Expect(p.What).To(Equal("row"))
		})

		It("reads cells as plain text: color tags dropped, escapes undone, brackets kept", func() {
			t := newTable()
			t.SetCell(1, 0, tview.NewTableCell("[red]hot[-]"))
			t.SetCell(1, 1, tview.NewTableCell(render.EscapeTags("[[1]] a[0]")))
			t.SetCell(1, 2, tview.NewTableCell("[#ff0000:-:b]x[-:-:-]"))
			t.Select(1, 0)
			p, _ := TableRow(t)
			Expect(p.Text).To(Equal("NAME: hot\nSIZE: [[1]] a[0]\nNOTE: x"))
		})

		It("refuses the header, a message row and an empty table", func() {
			t := newTable()
			_, err := TableRow(t)
			Expect(err).To(MatchError(ErrNothingSelected))
			t.SetCell(1, 0, tview.NewTableCell("no rows").SetSelectable(false))
			t.Select(1, 0)
			_, err = TableRow(t)
			Expect(err).To(MatchError(ErrNothingSelected))
		})

		It("masks DSN-shaped passwords", func() {
			t := newTable()
			t.SetCell(1, 0, tview.NewTableCell("postgres://u:pw@h/db"))
			t.Select(1, 0)
			p, _ := TableRow(t)
			Expect(p.Text).NotTo(ContainSubstring(":pw@"))
		})
	})
})

func lineIndex(lines []string, s string) int {
	for i, l := range lines {
		if l == s {
			return i
		}
	}
	return -1
}
