package theme

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/gdamore/tcell/v2"
)

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// ParseColor parses a profile color: a tcell color name such as "red" or
// "darkorange" (case-insensitive), or #RRGGBB. An empty string means "no
// color" and yields tcell.ColorDefault with no error. Anything else is an
// error and also yields tcell.ColorDefault, so callers can fall back by
// ignoring the color.
func ParseColor(s string) (tcell.Color, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return tcell.ColorDefault, nil
	}
	if hexColor.MatchString(s) {
		return tcell.GetColor(strings.ToLower(s)), nil
	}
	if c, ok := tcell.ColorNames[strings.ToLower(s)]; ok && c.Hex() >= 0 {
		return c, nil
	}
	return tcell.ColorDefault, fmt.Errorf("invalid color %q: use a color name such as red or darkorange, or #RRGGBB", s)
}

// Hex returns c as a tview color tag value ("#rrggbb").
func Hex(c tcell.Color) string {
	return fmt.Sprintf("#%06x", c.Hex())
}

// ContrastFg returns black or white (as a tview tag value), whichever is more
// readable on a background of color bg.
func ContrastFg(bg tcell.Color) string {
	r, g, b := bg.RGB()
	if (299*r+587*g+114*b)/1000 > 140 {
		return "#000000"
	}
	return "#ffffff"
}
