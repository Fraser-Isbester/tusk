// Package model1 holds the table data the layers hand to each other: a
// renderer fills rows, the model filters and orders them, and the ui paints
// them. It knows nothing about Postgres or about the terminal widgets.
package model1

import (
	"time"

	"github.com/gdamore/tcell/v2"
)

// HeaderColumn describes one column of a table.
type HeaderColumn struct {
	Name string
	// Expand gives the column the table's spare width.
	Expand bool
}

// Header is a table's columns, left to right.
type Header []HeaderColumn

// Columns builds a Header from names. A name that starts with "*" expands.
func Columns(names ...string) Header {
	h := make(Header, len(names))
	for i, n := range names {
		if len(n) > 1 && n[0] == '*' {
			h[i] = HeaderColumn{Name: n[1:], Expand: true}
			continue
		}
		h[i] = HeaderColumn{Name: n}
	}
	return h
}

// Cell is one rendered value. Text is drawn as tview draws any cell, so a
// renderer escapes whatever must not be read as a color tag.
type Cell struct {
	Text  string
	Color tcell.Color
	Attrs tcell.AttrMask
}

// Row is one resource rendered for a table.
type Row struct {
	// ID identifies the resource across refreshes, so the cursor can follow
	// it. It must be comparable. Nil, or the empty string, is a row with no
	// identity.
	ID    any
	Cells []Cell
	// Match is what a filter is tested against: the values a user would
	// search for, which are not always the cells shown. Nil means the cells.
	Match []string
}

// Add appends cells of one color.
func (r *Row) Add(color tcell.Color, texts ...string) {
	for _, t := range texts {
		r.Cells = append(r.Cells, Cell{Text: t, Color: color})
	}
}

// Note is a line shown in the body of a table in place of rows: why it is
// empty, or what could not be loaded. It can not be selected.
type Note struct {
	Text  string
	Color tcell.Color
	// Expand lets the note run past the first column's width.
	Expand bool
}

// SortColumn names the column a table is ordered by. The zero value is the
// order the rows arrived in.
type SortColumn struct {
	Name string
	Asc  bool
}

// Status says whether the rows of a table came from its latest fetch. The
// zero value is a table that has not fetched yet.
//
// A failed fetch never clears rows: the table keeps the last good ones and
// marks them stale, so an outage can not be mistaken for an idle server.
type Status struct {
	Err      error
	LastGood time.Time
}

// Loaded reports whether any fetch has ever succeeded.
func (s Status) Loaded() bool { return !s.LastGood.IsZero() }

// Stale reports whether the rows are older than the latest fetch.
func (s Status) Stale() bool { return s.Err != nil && s.Loaded() }

// TableData is everything needed to paint one table once.
type TableData struct {
	Header Header
	Rows   []Row
	// Notes are drawn from the first body row down, under any rows.
	Notes  []Note
	Sort   SortColumn
	Status Status
}
