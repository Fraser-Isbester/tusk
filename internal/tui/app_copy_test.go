package tui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/clipboard"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// fakeClipboard records what it is asked to copy.
type fakeClipboard struct {
	mu    sync.Mutex
	texts []string
	err   error
}

func (f *fakeClipboard) Copy(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts = append(f.texts, text)
	return f.err
}

func (f *fakeClipboard) copied() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.texts...)
}

// runApp runs the application's event loop on a simulation screen, so key
// handling and QueueUpdateDraw work as they do in a terminal. Everything the
// spec does to widgets goes through onLoop, the way tview requires.
func runApp(a *App) {
	GinkgoHelper()
	sim := tcell.NewSimulationScreen("UTF-8")
	a.app.SetScreen(sim)
	a.app.SetRoot(a.layout, true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.app.Run()
	}()
	DeferCleanup(func() {
		a.app.Stop()
		Eventually(done).Should(BeClosed())
	})
	// The first QueueUpdate returns once the loop is serving updates.
	a.app.QueueUpdate(func() {})
}

// onLoop runs f on the event loop and waits for it.
func onLoop(a *App, f func()) { a.app.QueueUpdate(f) }

// pressOnLoop sends a rune key through the app's global input handling.
func pressOnLoop(a *App, r rune) (consumed bool) {
	onLoop(a, func() { consumed = press(a, r) == nil })
	return consumed
}

func status(a *App) string {
	var s string
	onLoop(a, func() { s = statusText(a) })
	return s
}

const slowSQL = "SELECT *\nFROM orders\nWHERE id = $1 AND note = '[red]'"

var _ = Describe("copy keys", func() {
	var (
		a    *App
		clip *fakeClipboard
	)

	BeforeEach(func() {
		clip = &fakeClipboard{}
		a = NewApp(testSession("test", "", "tester", false), nil, WithClipboard(clip))
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) {
			return []db.SlowQuery{{QueryID: 7, Query: slowSQL, Database: "shop", User: "alice", Calls: 3, TotalTime: 30, MeanTime: 10}}, nil
		})
		a.viewMap["databases"].(*views.Databases).SetFetch(func(context.Context) ([]db.DatabaseInfo, error) { return nil, nil })
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		runApp(a)
	})

	openSlow := func() {
		GinkgoHelper()
		onLoop(a, func() {
			a.viewMap["slow"].(*views.SlowQueries).Load([]db.SlowQuery{{QueryID: 7, Query: slowSQL, Database: "shop", User: "alice", Calls: 3, TotalTime: 30, MeanTime: 10}})
			a.switchView("slow")
			a.viewMap["slow"].(*views.SlowQueries).Table().Select(1, 0)
		})
	}

	It("y copies a statement's full SQL, unformatted, and flashes the size", func() {
		openSlow()
		Expect(pressOnLoop(a, 'y')).To(BeTrue(), "the key is consumed")

		Eventually(clip.copied).Should(Equal([]string{slowSQL}))
		Eventually(func() string { return status(a) }).Should(ContainSubstring(fmt.Sprintf("Copied %d chars (SQL)", utf8.RuneCountInString(slowSQL))))
		Expect(status(a)).NotTo(ContainSubstring("<?>help"), "the message replaces the hints")
	})

	It("Y copies the whole row as Key: value lines", func() {
		openSlow()
		pressOnLoop(a, 'Y')

		Eventually(clip.copied).Should(HaveLen(1))
		got := clip.copied()[0]
		Expect(got).To(ContainSubstring("Database: shop\nUser: alice\nQuery ID: 7\nCalls: 3\n"))
		Expect(got).To(ContainSubstring("Query:\n  SELECT *\n  FROM orders"))
		Eventually(func() string { return status(a) }).Should(ContainSubstring("(details)"))
	})

	It("copies from a detail page: a query's SQL", func() {
		onLoop(a, func() {
			q := db.Query{ResourceBase: db.ResourceBase{PID: 5, State: "completed"}, QueryText: "UPDATE t SET a = 1"}
			a.showDetail("query-detail", views.NewQueryDetailView(q, nil, a.display, nil, a.app, nil, a.showDetail))
		})
		pressOnLoop(a, 'y')
		Eventually(clip.copied).Should(Equal([]string{"UPDATE t SET a = 1"}))
	})

	It("copies from a detail page: a transaction's current statement", func() {
		onLoop(a, func() {
			t := db.Transaction{ResourceBase: db.ResourceBase{PID: 6}, QueryText: "DELETE FROM t", XactStart: time.Now()}
			d := views.NewTransactionDetailView(t, nil, a.display, nil, a.app, nil, a.showDetail)
			a.showDetail("txn-detail", d)
			DeferCleanup(d.Stop)
		})
		pressOnLoop(a, 'y')
		Eventually(clip.copied).Should(Equal([]string{"DELETE FROM t"}))
	})

	It("copies the selected row of a view that has no better payload", func() {
		onLoop(a, func() {
			rows := []db.DatabaseInfo{{Name: "shop", Size: 1 << 20, Owner: "alice"}}
			// The view fetches on start; have the fetch return the same rows.
			a.viewMap["databases"].(*views.Databases).SetFetch(func(context.Context) ([]db.DatabaseInfo, error) { return rows, nil })
			a.viewMap["databases"].(*views.Databases).Load(rows)
			a.switchView("databases")
			a.viewMap["databases"].Table().Select(1, 0)
		})
		pressOnLoop(a, 'y')
		Eventually(clip.copied).Should(HaveLen(1))
		Expect(clip.copied()[0]).To(And(ContainSubstring("shop"), ContainSubstring("alice")))
		Eventually(func() string { return status(a) }).Should(ContainSubstring("(row)"))
	})

	It("says so, and copies nothing, when nothing is selected", func() {
		onLoop(a, func() { a.switchView("databases") })
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("nothing selected"))
		Expect(clip.copied()).To(BeEmpty())
	})

	It("says so on pages with nothing to copy, such as help", func() {
		pressOnLoop(a, '?')
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("nothing to copy"))
		Expect(clip.copied()).To(BeEmpty())
	})

	It("reports a failed copy instead of claiming success", func() {
		clip.err = errors.New("boom")
		openSlow()
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("Copy failed: boom"))
		Expect(status(a)).NotTo(ContainSubstring("Copied"))
	})

	It("warns, rather than claims a full copy, when the text was truncated", func() {
		clip.err = &clipboard.TruncatedError{Copied: 55000, Total: 90000}
		openSlow()
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("Copied 55000 of 90000 bytes"))
		Expect(status(a)).To(ContainSubstring("truncated"))
	})

	It("strips control characters from what it hands the clipboard", func() {
		onLoop(a, func() {
			q := db.Query{ResourceBase: db.ResourceBase{PID: 5, State: "completed"}, QueryText: "SELECT 1\x1b]52;c;ZXZpbA==\a; --\rfoo"}
			a.showDetail("query-detail", views.NewQueryDetailView(q, nil, a.display, nil, a.app, nil, a.showDetail))
		})
		pressOnLoop(a, 'y')
		Eventually(clip.copied).Should(Equal([]string{"SELECT 1]52;c;ZXZpbA==; --foo"}))
	})

	It("stays inert while a text input has focus", func() {
		openSlow()
		onLoop(a, func() { a.showPrompt("command") })
		onLoop(a, func() { Expect(press(a, 'y')).NotTo(BeNil(), "the key is left for the input to type") })
		onLoop(a, func() { Expect(press(a, 'Y')).NotTo(BeNil()) })
		Expect(clip.copied()).To(BeEmpty())
	})

	It("puts the key hint back when the message expires", func() {
		clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		a.now = func() time.Time { return clock }
		openSlow()
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("Copied"))

		Expect(a.flashExpired()).To(BeFalse(), "still showing")
		clock = clock.Add(flashFor + time.Second)
		Expect(a.flashExpired()).To(BeTrue(), "expired exactly once")
		Expect(a.flashExpired()).To(BeFalse())
		onLoop(a, a.updateStatus)
		Expect(status(a)).To(ContainSubstring("<y>copy"))
	})

	It("advertises y in the status bar and both keys in help", func() {
		Expect(status(a)).To(ContainSubstring("<y>copy"))
		help := strings.Join(helpLines(), "\n")
		Expect(help).To(And(ContainSubstring("y"), ContainSubstring("Copy the SQL"), ContainSubstring("Copy the whole row")))
	})
})

var _ = Describe("clipboard modes in the app", func() {
	It("off: no hint, and the key says why instead of copying", func() {
		a := NewApp(testSessionWith("test", func(p *session.Parts) { p.Clipboard = clipboard.Off }), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) { return []db.SlowQuery{{Query: "SELECT 1"}}, nil })
		runApp(a)
		Expect(status(a)).NotTo(ContainSubstring("<y>copy"))

		onLoop(a, func() {
			a.viewMap["slow"].(*views.SlowQueries).Load([]db.SlowQuery{{Query: "SELECT 1"}})
			a.switchView("slow")
			a.viewMap["slow"].Table().Select(1, 0)
		})
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("clipboard is disabled"))
	})

	It("osc52: the escape sequence is written from the event loop, carrying the SQL", func() {
		a := NewApp(testSessionWith("test", func(p *session.Parts) { p.Clipboard = clipboard.OSC52 }), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) { return []db.SlowQuery{{Query: "SELECT 'tmux'"}}, nil })
		var (
			mu   sync.Mutex
			seqs []string
		)
		a.tty = func(seq string) error {
			mu.Lock()
			defer mu.Unlock()
			seqs = append(seqs, seq)
			return nil
		}
		runApp(a)

		onLoop(a, func() {
			a.viewMap["slow"].(*views.SlowQueries).Load([]db.SlowQuery{{Query: "SELECT 'tmux'"}})
			a.switchView("slow")
			a.viewMap["slow"].Table().Select(1, 0)
		})
		pressOnLoop(a, 'y')

		Eventually(func() int { mu.Lock(); defer mu.Unlock(); return len(seqs) }).Should(Equal(1))
		mu.Lock()
		seq := seqs[0]
		mu.Unlock()
		Expect(seq).To(HavePrefix("\x1b]52;c;"))
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b]52;c;"), "\a"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(Equal("SELECT 'tmux'"))
		Eventually(func() string { return status(a) }).Should(ContainSubstring("Copied 13 chars (SQL)"))
	})
})
