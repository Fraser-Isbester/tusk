package tui

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/tui/workspace"
)

var _ = Describe("Header", func() {
	sampleState := func() HeaderState {
		return HeaderState{
			Profile:       "prod-primary",
			ProfileColor:  tcell.ColorDefault,
			Database:      "orders",
			User:          "tusk_ro",
			ReadOnly:      false,
			ServerVersion: "PostgreSQL 16.4",
			ServerUptime:  48*time.Hour + 15*time.Minute,
			ActiveConns:   12,
			BlockedConns:  2,
			IdleConns:     18,
			IdleTxnConns:  1,
			TotalConns:    33,
			MaxConns:      100,
			CacheHitRatio: 0.994,
			TPS:           1420,
			Refresh:       2 * time.Second,
			ActiveView:    "queries",
			Caps:          workspace.DefaultCapabilities(),
		}
	}

	Describe("HeaderHeight", func() {
		It("returns 3 for compact mode and 8 for expanded mode", func() {
			Expect(HeaderHeight(false)).To(Equal(3))
			Expect(HeaderHeight(true)).To(Equal(8))
		})
	})

	Describe("Compact 3-line mode", func() {
		It("renders exactly 3 lines with full metrics, meters, and wordmark at 140 cols", func() {
			s := sampleState()
			out := RenderHeader(s, 140)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(3))

			for i, l := range lines {
				Expect(tview.TaggedStringWidth(l)).To(BeNumerically("<=", 140), "line %d overflowed width 140", i+1)
			}

			// Line 1: identity, [RW], meters, right-aligned TUSK wordmark.
			Expect(lines[0]).To(ContainSubstring("prod-primary"))
			Expect(lines[0]).To(ContainSubstring("orders"))
			Expect(lines[0]).To(ContainSubstring("[RW"))
			Expect(lines[0]).To(ContainSubstring("Conns"))
			Expect(lines[0]).To(ContainSubstring("33/100"))
			Expect(lines[0]).To(ContainSubstring("█"))
			Expect(lines[0]).To(ContainSubstring("Cache"))
			Expect(lines[0]).To(ContainSubstring("99.4%"))
			Expect(strings.HasSuffix(lines[0], HeaderWordmark+"[-::-]")).To(BeTrue())

			// Line 2: operational metrics with · separators.
			Expect(lines[1]).To(ContainSubstring("PostgreSQL 16.4"))
			Expect(lines[1]).To(ContainSubstring("12 active"))
			Expect(lines[1]).To(ContainSubstring("2 blocked"))
			Expect(lines[1]).To(ContainSubstring("18 idle"))
			Expect(lines[1]).To(ContainSubstring("1 idle-in-txn"))
			Expect(lines[1]).To(ContainSubstring("TPS"))
			Expect(lines[1]).To(ContainSubstring("1420/s"))
			Expect(lines[1]).To(ContainSubstring("Uptime"))
			Expect(lines[1]).To(ContainSubstring("Refresh"))
			Expect(lines[1]).To(ContainSubstring("2s"))

			// Line 3: contextual keys + agent + <ctrl-e> more.
			Expect(lines[2]).To(ContainSubstring("cancel"))
			Expect(lines[2]).To(ContainSubstring("terminate"))
			Expect(lines[2]).To(ContainSubstring("<ctrl-y>"))
			Expect(lines[2]).To(ContainSubstring("agent"))
			Expect(lines[2]).To(ContainSubstring("<ctrl-e>"))
			Expect(lines[2]).To(ContainSubstring("more"))
		})

		It("fits cleanly within 80 columns without wrapping or overflow", func() {
			s := sampleState()
			out := RenderHeader(s, 80)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(3))

			for i, l := range lines {
				Expect(tview.TaggedStringWidth(l)).To(BeNumerically("<=", 80), "line %d overflowed width 80", i+1)
			}
			Expect(lines[0]).To(ContainSubstring("prod-primary"))
			Expect(lines[1]).To(ContainSubstring("12 active"))
			Expect(lines[2]).To(ContainSubstring("<ctrl-e>"))
			Expect(lines[2]).To(ContainSubstring("more"))
		})

		It("fits cleanly even at very narrow 40 columns", func() {
			s := sampleState()
			s.Profile = "very-long-production-cluster-profile-name"
			out := RenderHeader(s, 40)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(3))

			for i, l := range lines {
				Expect(tview.TaggedStringWidth(l)).To(BeNumerically("<=", 40), "line %d overflowed width 40", i+1)
			}
			Expect(lines[2]).To(ContainSubstring("<ctrl-e>"))
		})

		It("shows [RO] badge and omits write keys in read-only mode", func() {
			s := sampleState()
			s.ReadOnly = true
			s.Caps = workspace.DefaultCapabilities().Effective(true)

			out := RenderHeader(s, 140)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(3))

			Expect(lines[0]).To(ContainSubstring("[RO"))
			Expect(lines[0]).NotTo(ContainSubstring("[RW"))
			Expect(lines[2]).NotTo(ContainSubstring("cancel"))
			Expect(lines[2]).NotTo(ContainSubstring("terminate"))
			Expect(lines[2]).NotTo(ContainSubstring("plugins"))
			Expect(lines[2]).To(ContainSubstring("detail"))
			Expect(lines[2]).To(ContainSubstring("copy"))
			Expect(lines[2]).To(ContainSubstring("<ctrl-e>"))
		})

		It("renders DEMO, PAUSED, and DISCONNECTED status badges on line 1", func() {
			s := sampleState()
			s.Demo = true
			s.Paused = true
			s.Health = health.Status{State: health.Disconnected}

			out := RenderHeader(s, 140)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(3))
			Expect(lines[0]).To(ContainSubstring("DEMO"))
			Expect(lines[0]).To(ContainSubstring("PAUSED"))
			Expect(lines[0]).To(ContainSubstring("DISCONNECTED"))
		})

		It("replaces line 3 keys with a transient Message when set", func() {
			s := sampleState()
			s.Message = "Copied SQL to clipboard"
			s.MessageColor = "#00D700"

			out := RenderHeader(s, 100)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(3))
			Expect(lines[2]).To(ContainSubstring("Copied SQL to clipboard"))
			Expect(lines[2]).NotTo(ContainSubstring("<ctrl-e>"))
		})
	})

	Describe("Expanded 8-line mode", func() {
		It("renders exactly 8 lines with the classic TUSK ASCII logo and <ctrl-e> less", func() {
			s := sampleState()
			s.Expanded = true

			out := RenderHeader(s, 140)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(8))

			for i, l := range lines {
				Expect(tview.TaggedStringWidth(l)).To(BeNumerically("<=", 140), "expanded line %d overflowed width 140", i+1)
			}

			Expect(out).To(ContainSubstring("Profile:"))
			Expect(out).To(ContainSubstring("User:"))
			Expect(out).To(ContainSubstring("Uptime:"))
			Expect(out).To(ContainSubstring("Conns:"))
			Expect(out).To(ContainSubstring("Cache:"))
			Expect(out).To(ContainSubstring("TPS:"))
			Expect(out).To(ContainSubstring("Refresh:"))
			Expect(out).To(ContainSubstring(`_______ _     _ _______ _     _`))
			Expect(lines[7]).To(ContainSubstring("<ctrl-e>"))
			Expect(lines[7]).To(ContainSubstring("less"))
		})

		It("omits the ASCII logo cleanly when narrow so no line overflows", func() {
			s := sampleState()
			s.Expanded = true

			out := RenderHeader(s, 80)
			lines := strings.Split(out, "\n")
			Expect(lines).To(HaveLen(8))

			Expect(lines[7]).To(ContainSubstring("<ctrl-e>"))
			Expect(lines[7]).To(ContainSubstring("less"))
		})

		It("truncates every line to the width, never inside a tag or an escaped bracket", func() {
			s := sampleState()
			s.Expanded = true
			s.Profile = "very-long-production-cluster-profile-name"
			s.Database = "日本語データベース[prod]"
			s.ServerVersion = strings.Repeat("PostgreSQL 16.4 ", 10)
			s.Demo, s.Paused = true, true

			for width := 16; width <= 140; width++ {
				lines := strings.Split(RenderHeader(s, width), "\n")
				Expect(lines).To(HaveLen(8))
				for i, l := range lines {
					Expect(tview.TaggedStringWidth(l)).To(BeNumerically("<=", width), "line %d at width %d: %q", i+1, width, l)
					// What is shown is the start of the full line, so no
					// markup leaked into the text.
					tv := tview.NewTextView().SetDynamicColors(true).SetText(l)
					Expect(tv.GetText(true)).NotTo(MatchRegexp(`::|#[0-9A-Fa-f]{6}|\[-`), "line %d at width %d", i+1, width)
				}
				Expect(lines[0]).To(ContainSubstring("…"))
			}
		})
	})
})

var _ = Describe("header key hints", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", ""), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		a.updateHeader()
	})
	header := func() string { return a.header.GetText(true) }

	It("follow the view on every navigation, without waiting for a poll", func() {
		Expect(header()).To(ContainSubstring("terminate"))

		a.switchView("rules")
		Expect(header()).NotTo(ContainSubstring("terminate"))

		a.switchView("queries")
		Expect(header()).To(ContainSubstring("terminate"))

		a.showDetail("help-detail", tview.NewBox())
		Expect(header()).NotTo(ContainSubstring("terminate"))

		a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
		Expect(header()).To(ContainSubstring("terminate"))
	})

	It("offer explain only where it is available, like the status bar", func() {
		Expect(header()).To(ContainSubstring("explain"))
		off := NewApp(testSession("test", ""), nil, WithExplain(false))
		DeferCleanup(func() {
			for _, v := range off.viewMap {
				v.Stop()
			}
		})
		off.updateHeader()
		Expect(off.header.GetText(true)).NotTo(ContainSubstring("explain"))
	})
})
