package render

import (
	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/theme"
)

// Level is how much attention a row asks for. The levels are ordered, so the
// worse of two is their max, and the zero value is a row with nothing wrong.
type Level int

// The levels, from nothing to flag to in trouble.
const (
	LevelOK Level = iota
	LevelWarn
	LevelCrit
)

// Color is the color of a row at this level.
func (l Level) Color() tcell.Color {
	switch l {
	case LevelCrit:
		return theme.ColorRed
	case LevelWarn:
		return theme.ColorYellow
	}
	return theme.ColorFg
}
