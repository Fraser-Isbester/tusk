package tui

import (
	"io"

	"github.com/jackc/pgx/v5/pgconn"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The status bar's health slot, driven by what fetchers report. Reports go
// straight to the App's tracker; the specs repaint explicitly, as the status
// clock does once a second.
var _ = Describe("connection health indicator", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", "", "tester", false), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	repaint := func() {
		a.updateStatus()
		a.updateHeader()
	}
	reportAll := func(err error) {
		for _, s := range []string{"queries", "transactions", "locks", "server-info"} {
			a.health.Report(s, err)
		}
	}

	It("is a quiet dot while healthy", func() {
		reportAll(nil)
		repaint()

		Expect(statusText(a)).To(ContainSubstring("● ok"))
		Expect(statusText(a)).NotTo(ContainSubstring("DEGRADED"))
		Expect(statusText(a)).NotTo(ContainSubstring("DISCONNECTED"))
		Expect(a.header.GetText(true)).NotTo(ContainSubstring("DISCONNECTED"))
	})

	It("names the failing resources when degraded, with the age of the last good data", func() {
		reportAll(nil)
		a.health.Report("locks", io.ErrUnexpectedEOF)
		a.health.Report("tables", &pgconn.PgError{Code: "42501"})
		repaint()

		Expect(statusText(a)).To(And(
			ContainSubstring("DEGRADED"),
			ContainSubstring("locks, tables"),
			ContainSubstring("last good 0s ago"),
		))
		Expect(statusText(a)).NotTo(ContainSubstring("DISCONNECTED"))
		Expect(a.header.GetText(true)).To(ContainSubstring("connection lost"), "the header spells out the cause")
	})

	It("is disconnected when everything fails, and says why in the header", func() {
		reportAll(nil)
		reportAll(io.ErrUnexpectedEOF)
		repaint()

		Expect(statusText(a)).To(And(ContainSubstring("DISCONNECTED"), ContainSubstring("last good")))
		Expect(a.header.GetText(true)).To(And(ContainSubstring("DISCONNECTED"), ContainSubstring("connection lost")))
	})

	It("says there is no data when nothing ever succeeded", func() {
		reportAll(io.ErrUnexpectedEOF)
		repaint()

		Expect(statusText(a)).To(And(ContainSubstring("DISCONNECTED"), ContainSubstring("no data yet")))
	})

	It("composes with the pause badge", func() {
		reportAll(nil)
		reportAll(io.ErrUnexpectedEOF)
		press(a, 'p')
		repaint()

		Expect(statusText(a)).To(And(ContainSubstring("PAUSED"), ContainSubstring("DISCONNECTED"), ContainSubstring("<p>resume")))
		Expect(a.header.GetText(true)).To(And(ContainSubstring("PAUSED"), ContainSubstring("DISCONNECTED")))
	})

	It("recovers on the next good reports, without a restart", func() {
		reportAll(nil)
		reportAll(io.ErrUnexpectedEOF)
		repaint()
		Expect(statusText(a)).To(ContainSubstring("DISCONNECTED"))

		reportAll(nil)
		repaint()
		Expect(statusText(a)).To(ContainSubstring("● ok"))
		Expect(statusText(a)).NotTo(ContainSubstring("DISCONNECTED"))
		Expect(a.header.GetText(true)).NotTo(ContainSubstring("DISCONNECTED"))
	})

	It("never puts error text in the status bar, only fixed source names", func() {
		reportAll(nil)
		a.health.Report("locks", &pgconn.PgError{Code: "XX000", Message: "password=hunter2"})
		repaint()

		Expect(statusText(a)).NotTo(ContainSubstring("hunter2"))
		Expect(a.header.GetText(true)).NotTo(ContainSubstring("hunter2"))
	})
})
