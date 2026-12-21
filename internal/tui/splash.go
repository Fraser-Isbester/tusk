package tui

import (
	"fmt"
	"unicode/utf8"

	"github.com/fraser-isbester/tusk/internal/tui/theme"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// LogoBig is the elephant + TUSK splash art shown on startup when the terminal
// is wide and tall enough.
var LogoBig = []string{
	`            ___                                        `,
	`         .-'   '-.                                     `,
	`       .'  o   o  '.     _______ _     _ _______ _    _`,
	`      /   \  _  /   \       |    |     | |______ |___/ `,
	`     |  _  \| |/  _  |      |    |_____| ______| |   \_`,
	`     | ( )  | |  ( ) |                                 `,
	`      \    /   \    /     PostgreSQL Monitor & Copilot `,
	`       '--'     '--'                                   `,
}

// LogoSmall is the compact fallback splash art for smaller terminals.
var LogoSmall = []string{
	` _______ _     _ _______ _    _`,
	`    |    |     | |______ |___/ `,
	`    |    |_____| ______| |   \_`,
}

// Splash renders the centered elephant/tusk startup splash screen.
type Splash struct {
	*tview.Box
	version string
}

// NewSplash instantiates a new splash screen with the given version string.
func NewSplash(version string) *Splash {
	s := &Splash{
		Box:     tview.NewBox(),
		version: version,
	}
	s.SetBackgroundColor(tcell.ColorDefault)
	return s
}

// Draw renders the splash art and version centered in the box.
func (s *Splash) Draw(screen tcell.Screen) {
	s.Box.DrawForSubclass(screen, s)
	x, y, w, h := s.GetInnerRect()
	if w <= 0 || h <= 0 {
		return
	}
	l := layoutSplash(w, h)
	for i, line := range l.art {
		tview.Print(screen, "[::b]"+line,
			x, y+l.top+i, w, tview.AlignCenter, theme.ColorLogo)
	}
	if s.version != "" {
		rev := fmt.Sprintf("[#808080]Version [white::b]%s[-]", s.version)
		tview.Print(screen, rev, x, y+l.rev, w, tview.AlignCenter, tcell.ColorDefault)
	}
}

type splashLayout struct {
	art      []string
	top, rev int
}

// layoutSplash centers the art and version vertically. Big art is used when it
// fits, otherwise small art, otherwise the version line alone.
func layoutSplash(w, h int) splashLayout {
	for _, art := range [][]string{LogoBig, LogoSmall} {
		if fitsSplash(art, w, h) {
			top := max(0, (h-len(art)-2)/2)
			return splashLayout{art: art, top: top, rev: top + len(art) + 1}
		}
	}
	mid := max(0, (h-1)/2)
	return splashLayout{top: mid, rev: mid}
}

func fitsSplash(art []string, w, h int) bool {
	if len(art)+2 > h {
		return false
	}
	for _, line := range art {
		if utf8.RuneCountInString(line) > w {
			return false
		}
	}
	return true
}
