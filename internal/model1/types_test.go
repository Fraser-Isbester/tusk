package model1

import (
	"errors"
	"time"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Columns", func() {
	It("builds one column per name, left to right", func() {
		Expect(Columns("TABLE", "INDEX", "SCANS")).To(Equal(Header{
			{Name: "TABLE"}, {Name: "INDEX"}, {Name: "SCANS"},
		}))
	})

	It("is an empty header for no names", func() {
		Expect(Columns()).To(BeEmpty())
	})

	DescribeTable("reads a leading * as the mark of a column that expands",
		func(name string, want HeaderColumn) {
			Expect(Columns(name)).To(Equal(Header{want}))
		},
		Entry("a plain name does not expand", "NAME", HeaderColumn{Name: "NAME"}),
		Entry("a starred name expands, and loses the star", "*NAME", HeaderColumn{Name: "NAME", Expand: true}),
		Entry("only the first star is the mark", "**NAME", HeaderColumn{Name: "*NAME", Expand: true}),
		Entry("a star further in is part of the name", "DEAD*", HeaderColumn{Name: "DEAD*"}),
		Entry("a lone star is a name, not a mark", "*", HeaderColumn{Name: "*"}),
		Entry("an empty name stays empty", "", HeaderColumn{}),
	)

	It("lets more than one column expand", func() {
		Expect(Columns("PID", "*APP", "STATE", "*WAIT")).To(Equal(Header{
			{Name: "PID"}, {Name: "APP", Expand: true}, {Name: "STATE"}, {Name: "WAIT", Expand: true},
		}))
	})
})

var _ = Describe("Row.Add", func() {
	It("appends one cell per text, in the given color and with no attributes", func() {
		var r Row
		r.Add(tcell.ColorYellow, "4302", "4301", "relation")
		Expect(r.Cells).To(Equal([]Cell{
			{Text: "4302", Color: tcell.ColorYellow},
			{Text: "4301", Color: tcell.ColorYellow},
			{Text: "relation", Color: tcell.ColorYellow},
		}))
	})

	It("adds after the cells already there, so one row can mix colors", func() {
		var r Row
		r.Add(tcell.ColorWhite, "4302", "idle")
		r.Add(tcell.ColorRed, "long-txn")
		Expect(r.Cells).To(Equal([]Cell{
			{Text: "4302", Color: tcell.ColorWhite},
			{Text: "idle", Color: tcell.ColorWhite},
			{Text: "long-txn", Color: tcell.ColorRed},
		}))
	})

	It("keeps an empty text as an empty cell, so the columns stay in step", func() {
		var r Row
		r.Add(tcell.ColorWhite, "4302", "", "idle")
		Expect(r.Cells).To(Equal([]Cell{
			{Text: "4302", Color: tcell.ColorWhite},
			{Text: "", Color: tcell.ColorWhite},
			{Text: "idle", Color: tcell.ColorWhite},
		}))
	})

	It("adds nothing for no texts", func() {
		var r Row
		r.Add(tcell.ColorWhite)
		Expect(r.Cells).To(BeEmpty())
	})

	It("leaves the identity and the match values alone", func() {
		r := Row{ID: 4302, Match: []string{"alice"}}
		r.Add(tcell.ColorWhite, "4302")
		Expect(r.ID).To(Equal(4302))
		Expect(r.Match).To(Equal([]string{"alice"}))
	})
})

var _ = Describe("Status", func() {
	boom := errors.New("boom")
	at := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)

	DescribeTable("tells a table that never loaded from one whose rows went stale",
		func(st Status, loaded, stale bool) {
			Expect(st.Loaded()).To(Equal(loaded), "Loaded")
			Expect(st.Stale()).To(Equal(stale), "Stale")
		},
		Entry("the zero value has not fetched yet", Status{}, false, false),
		Entry("a first fetch that failed has no rows to be stale", Status{Err: boom}, false, false),
		Entry("a fetch that succeeded is loaded and current", Status{LastGood: at}, true, false),
		Entry("a failure after a success leaves stale rows", Status{Err: boom, LastGood: at}, true, true),
	)
})
