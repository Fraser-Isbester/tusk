// Package splash computes the frames of the startup animation. Frames are pure
// functions of elapsed time and terminal size, so a late or dropped redraw
// never changes what is shown at a given moment.
package splash

// cellAspect is how much taller than wide a terminal cell is. Vertical
// distances are multiplied by it so rings and waves look round.
const cellAspect = 2.0

// Cell is one terminal cell of a frame.
type Cell struct {
	// Rune is what to draw; zero means blank.
	Rune rune
	// Level is the brightness, from 0 (the background) to 1 (the logo color).
	Level float64
	// Glint, from 0 to 1, pulls the color toward the foreground color for
	// shimmer highlights and wave crests.
	Glint float64
	// Open is set once the reveal wave has passed: the splash is gone from this
	// cell and whatever lies beneath shows through.
	Open bool
}

// Frame is a grid of cells, addressed as Frame[y][x].
type Frame [][]Cell

func newFrame(w, h int) Frame {
	w, h = max(w, 0), max(h, 0)
	f := make(Frame, h)
	for y := range f {
		f[y] = make([]Cell, w)
	}
	return f
}

// Scene describes the screen the animation plays on. Any size is valid, zero
// included.
type Scene struct {
	W, H int
	// Art is the logo, centered horizontally with its first row at Top. It may
	// be empty.
	Art []string
	Top int
}

// center returns the focal point of the animation: the middle of the art, or
// the middle of the screen when there is no art.
func (s Scene) center() (x, y float64) {
	x = float64(s.W-1) / 2
	y = float64(s.H-1) / 2
	if len(s.Art) > 0 {
		y = float64(s.Top) + float64(len(s.Art)-1)/2
	}
	return x, y
}
