package ui

import (
	"errors"
	"io"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var (
	errBoom  = errors.New("boom")
	lastGood = time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)
)

// cellStyle returns the color and attributes a cell is drawn with.
func cellStyle(c *tview.TableCell) (tcell.Color, tcell.AttrMask) {
	fg, _, attrs := c.Style.Decompose()
	return fg, attrs
}

// painted draws t on a screen of its own, width by height, and returns the
// screen for the spec to read as a person would.
func painted(t *tview.Table, width, height int) tcell.SimulationScreen {
	GinkgoHelper()
	screen := tcell.NewSimulationScreen("UTF-8")
	Expect(screen.Init()).To(Succeed())
	DeferCleanup(screen.Fini)
	screen.SetSize(width, height)

	t.SetRect(0, 0, width, height)
	t.Draw(screen)
	screen.Show()
	return screen
}

// lineOf returns line y of a screen as text.
func lineOf(screen tcell.SimulationScreen, y int) string {
	width, _ := screen.Size()
	var line strings.Builder
	for x := 0; x < width; x++ {
		s, _, _ := screen.Get(x, y)
		line.WriteString(s)
	}
	return line.String()
}

// topLine draws t and returns the first line of it: the top border, with the
// title in it as a person reads it.
func topLine(t *tview.Table) string {
	GinkgoHelper()
	return lineOf(painted(t, 72, 5), 0)
}

var _ = Describe("Decorate", func() {
	var t *tview.Table

	BeforeEach(func() {
		t = tview.NewTable()
		t.SetBorder(true)
	})

	DescribeTable("gives a table whose rows are current its plain title and border",
		func(st model1.Status) {
			Decorate(t, st)

			Expect(t.GetTitle()).To(BeEmpty())
			Expect(t.GetBorderColor()).To(Equal(theme.ColorBorder))
		},
		Entry("before the first fetch", model1.Status{}),
		Entry("after a fetch that succeeded", model1.Status{LastGood: lastGood}),
	)

	It("names the problem in an ERROR title on a red border when no fetch ever succeeded", func() {
		Decorate(t, model1.Status{Err: errBoom})

		Expect(t.GetTitle()).To(Equal("[#FF5F5F::b] ERROR [-::-] boom "))
		Expect(t.GetBorderColor()).To(Equal(theme.ColorRed))
	})

	It("says STALE, and when the rows were last good, for a failure after a success", func() {
		Decorate(t, model1.Status{Err: errBoom, LastGood: lastGood})

		Expect(t.GetTitle()).To(Equal("[#FF5F5F::b] STALE [-::-] last good 15:04:05 [#FF5F5F]boom[-] "))
		Expect(t.GetBorderColor()).To(Equal(theme.ColorRed))
	})

	It("takes the marks off again once the table is healthy, which is how recovery shows", func() {
		Decorate(t, model1.Status{Err: errBoom, LastGood: lastGood})
		Decorate(t, model1.Status{LastGood: lastGood.Add(time.Minute)})

		Expect(t.GetTitle()).To(BeEmpty())
		Expect(t.GetBorderColor()).To(Equal(theme.ColorBorder))
	})

	It("words the failure for a person instead of showing the raw error", func() {
		Decorate(t, model1.Status{Err: io.ErrUnexpectedEOF})

		Expect(t.GetTitle()).To(ContainSubstring("connection lost"))
		Expect(t.GetTitle()).NotTo(ContainSubstring(io.ErrUnexpectedEOF.Error()))
	})

	DescribeTable("escapes the message, so that text which looks like a color tag is read as text",
		func(st model1.Status, title string) {
			st.Err = errors.New("relation [red]orders[-] is gone")

			Decorate(t, st)

			Expect(t.GetTitle()).To(Equal(title))
			Expect(topLine(t)).To(ContainSubstring("relation [red]orders[-] is gone"))
		},
		Entry("in the ERROR title", model1.Status{},
			"[#FF5F5F::b] ERROR [-::-] relation [red[]orders[-[] is gone "),
		Entry("in the STALE title", model1.Status{LastGood: lastGood},
			"[#FF5F5F::b] STALE [-::-] last good 15:04:05 [#FF5F5F]relation [red[]orders[-[] is gone[-] "),
	)

	It("draws the title at the left end of the border", func() {
		Decorate(t, model1.Status{Err: errBoom})

		line := []rune(topLine(t))
		Expect(string(line[1:])).To(HavePrefix(" ERROR  boom "), "right after the corner")
	})
})

var _ = Describe("Placeholder", func() {
	It("is the reason a table that never loaded has no rows: red, and free to run past the first column", func() {
		note, ok := Placeholder(model1.Status{Err: errBoom})

		Expect(ok).To(BeTrue())
		Expect(note).To(Equal(model1.Note{Text: "Cannot load: boom", Color: theme.ColorRed, Expand: true}))
	})

	DescribeTable("is not there for a table that has nothing to explain",
		func(st model1.Status) {
			note, ok := Placeholder(st)

			Expect(ok).To(BeFalse())
			Expect(note).To(BeZero())
		},
		Entry("before the first fetch", model1.Status{}),
		Entry("after a fetch that succeeded", model1.Status{LastGood: lastGood}),
		Entry("after a failure that left stale rows: the border says it", model1.Status{Err: errBoom, LastGood: lastGood}),
	)

	It("words the failure for a person instead of showing the raw error", func() {
		note, _ := Placeholder(model1.Status{Err: io.ErrUnexpectedEOF})

		Expect(note.Text).To(HavePrefix("Cannot load: connection lost"))
		Expect(note.Text).NotTo(ContainSubstring(io.ErrUnexpectedEOF.Error()))
	})

	It("escapes the message", func() {
		note, _ := Placeholder(model1.Status{Err: errors.New("relation [red]orders[-] is gone")})

		Expect(note.Text).To(Equal("Cannot load: relation [red[]orders[-[] is gone"))
	})
})

var _ = Describe("NoteRow", func() {
	var t *tview.Table

	BeforeEach(func() {
		t = tview.NewTable()
		t.SetCell(0, 0, tview.NewTableCell("SESSION"))
	})

	It("fills the first cell under the header with the note, where the cursor can not go", func() {
		NoteRow(t, model1.Note{Text: "No blocking", Color: theme.ColorDim, Expand: true})

		cell := t.GetCell(1, 0)
		color, attrs := cellStyle(cell)
		Expect(cell.Text).To(Equal("No blocking"))
		Expect(color).To(Equal(theme.ColorDim))
		Expect(attrs).To(BeZero())
		Expect(cell.NotSelectable).To(BeTrue())
		Expect(cell.Expansion).To(Equal(1))
		Expect(t.GetRowCount()).To(Equal(2))
		Expect(t.GetCell(0, 0).Text).To(Equal("SESSION"), "the header stays")
	})

	It("keeps a note that does not expand to the width of its column", func() {
		NoteRow(t, model1.Note{Text: "No rules configured", Color: theme.ColorDim})

		Expect(t.GetCell(1, 0).Expansion).To(BeZero())
	})

	It("draws the text as it is given: escaping is the caller's", func() {
		NoteRow(t, model1.Note{Text: "run [yellow]CREATE EXTENSION[-]", Color: theme.ColorFg})

		Expect(t.GetCell(1, 0).Text).To(Equal("run [yellow]CREATE EXTENSION[-]"))
	})
})

var _ = Describe("RestoreRow", func() {
	DescribeTable("returns the row to select after a redraw, 0 for none",
		func(old int, have bool, want string, now []string, row int) {
			Expect(RestoreRow(old, have, want, len(now), func(i int) string { return now[i] })).To(Equal(row))
		},
		Entry("the selected identity is where it was", 2, true, "b", []string{"a", "b", "c"}, 2),
		Entry("the selected identity moved down: its new row", 1, true, "a", []string{"c", "b", "a"}, 3),
		Entry("the selected identity moved up: its new row", 3, true, "c", []string{"c", "a", "b"}, 1),
		Entry("two rows hold the identity: the first", 3, true, "x", []string{"a", "x", "x"}, 2),
		Entry("the identity is found whatever the old row was", 0, true, "b", []string{"a", "b"}, 2),
		Entry("the identity is gone: the old row, while it exists", 2, true, "b", []string{"a", "c", "d"}, 2),
		Entry("the identity is gone and the table is shorter: the last row", 3, true, "c", []string{"a", "b"}, 2),
		Entry("no identity was selected: the old row", 2, false, "", []string{"a", "b", "c"}, 2),
		Entry("an identity that was not selected is not looked for", 3, false, "a", []string{"a", "b", "c"}, 3),
		Entry("no identity and the old row is past the end: the last row", 9, false, "", []string{"a", "b"}, 2),
		Entry("the cursor was on the header: none", 0, false, "", []string{"a", "b"}, 0),
		Entry("the cursor was nowhere: none", -1, false, "", []string{"a", "b"}, 0),
		Entry("there are no rows: none", 2, true, "b", []string{}, 0),
	)

	It("compares identities of any comparable type", func() {
		type backend struct{ pid, start int }
		now := []backend{{4301, 10}, {4301, 20}, {4302, 10}}

		row := RestoreRow(1, true, backend{4301, 20}, len(now), func(i int) backend { return now[i] })

		Expect(row).To(Equal(2))
	})
})

var _ = Describe("Reselect", func() {
	// untouched is what selects returns when Reselect selects no row at all,
	// and so leaves the cursor where it was. It is not a row number: putting
	// the cursor on the header, row 0, is a move like any other.
	const untouched = -1

	// selects returns the row Reselect selects in a table of a header and one
	// row per key.
	selects := func(reselect func(t *tview.Table), keys int) int {
		t := tview.NewTable()
		for row := 0; row <= keys; row++ {
			t.SetCell(row, 0, tview.NewTableCell("x"))
		}
		selected := untouched
		t.SetSelectionChangedFunc(func(row, _ int) { selected = row })
		reselect(t)
		return selected
	}

	DescribeTable("puts the cursor back on its row after a redraw, or leaves it alone",
		func(prevRow int, prevKey string, keys []string, row int) {
			Expect(selects(func(t *tview.Table) { Reselect(t, prevRow, prevKey, keys) }, len(keys))).To(Equal(row))
		},
		Entry("the row with the key is where it was", 2, "b", []string{"a", "b", "c"}, 2),
		Entry("the row with the key moved down: its new row", 1, "a", []string{"c", "b", "a"}, 3),
		Entry("the row with the key moved up: its new row", 3, "c", []string{"c", "a", "b"}, 1),
		Entry("two rows hold the key: the first", 3, "x", []string{"a", "x", "x"}, 2),
		Entry("the key is found whatever the old row was", 0, "b", []string{"a", "b"}, 2),
		Entry("the key is gone: the old row, while it exists", 3, "c", []string{"a", "b", "d"}, 3),
		Entry("the key is gone and the old row with it: left alone, not clamped", 3, "c", []string{"a", "b"}, untouched),
		Entry("an empty key is no key: the old row, not a row whose key is empty", 3, "", []string{"a", "", "c"}, 3),
		Entry("no key and the old row is past the end: left alone", 4, "", []string{"a", "b"}, untouched),
		Entry("the cursor was on the header: left alone", 0, "", []string{"a", "b"}, untouched),
	)

	It("takes a nil key for no key", func() {
		row := selects(func(t *tview.Table) { Reselect[any](t, 2, nil, []any{nil, nil, nil}) }, 3)

		Expect(row).To(Equal(2), "the old row, not the first row without a key")
	})

	It("takes an empty string for no key when keys are of any type", func() {
		row := selects(func(t *tview.Table) { Reselect[any](t, 3, "", []any{"a", "", "c"}) }, 3)

		Expect(row).To(Equal(3))
	})

	It("compares keys of any comparable type", func() {
		type backend struct{ pid, start int }
		keys := []backend{{4301, 10}, {4301, 20}, {4302, 10}}

		row := selects(func(t *tview.Table) { Reselect(t, 1, backend{4302, 10}, keys) }, len(keys))

		Expect(row).To(Equal(3))
	})
})
