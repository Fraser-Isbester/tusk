package splash

import (
	"math"
	"time"
)

const (
	// OpenFrom is when the iris/wave reveal begins uncovering the live TUI
	// beneath the splash.
	OpenFrom = 750 * time.Millisecond
	// Duration is the total length of the startup animation, at which point
	// every cell is Open.
	Duration = 1400 * time.Millisecond
	// FrameInterval is the target 30fps redraw cadence.
	FrameInterval = time.Second / 30
)

const (
	fadeInEnd    = 0.24 // seconds for logo to fade in
	shimmerStart = 0.16 // seconds when the shimmer sweep begins
	shimmerEnd   = 0.68 // seconds when the shimmer sweep finishes
	pulseStart   = 0.52 // seconds when the reveal wave starts building
	waveLambda   = 5.0  // ring spacing in cells
	waveFollow   = 0.36 // trailing ring amplitude
	artCover     = 0.22 // glint above which a wave crest hides the art
	minLevel     = 0.02 // brightness below which a cell is left blank
)

// crestRunes is the glyph ladder from a low swell to a bright crest.
var crestRunes = []rune{'.', '-', '~', '=', 'o', 'O', '@'}

// backdropRunes is the faint still surface texture.
var backdropRunes = []rune{'.', ',', '-', '~', '\'', '`'}

func cellHash(x, y, salt int) uint32 {
	// #nosec G115 -- screen coordinates are small, and a hash may wrap.
	h := uint32(x)*0x9e3779b1 ^ uint32(y)*0x85ebca6b ^ uint32(salt)*0xc2b2ae35
	h ^= h >> 15
	h *= 0x2c1b3c6d
	h ^= h >> 12
	h *= 0x297a2d39
	h ^= h >> 15
	return h
}

// smoothstep eases from 0 to 1 as v goes from 0 to end.
func smoothstep(end, v float64) float64 {
	if end <= 0 {
		if v >= 0 {
			return 1
		}
		return 0
	}
	t := min(max(v/end, 0), 1)
	return t * t * (3 - 2*t)
}

// waveTrain models the expanding reveal rings moving outward from the center.
type waveTrain struct {
	front, lag float64
	lambda     float64
	amp        float64
}

func newWaveTrain(tau, rmax float64) waveTrain {
	speed := rmax / (Duration - OpenFrom).Seconds()
	lag := speed * (OpenFrom.Seconds() - pulseStart)
	w := waveTrain{
		front: speed * tau,
		lag:   lag,
	}
	w.lambda = w.lag / max(math.Round(w.lag/waveLambda), 1)
	w.amp = (0.45 + 0.55*math.Exp(-w.front/(0.65*rmax))) * smoothstep(0.06, tau)
	return w
}

// apply lays the expanding rings at distance r over cell c: a bright leading
// crest, trailing ripples, and Open: true behind them.
func (w waveTrain) apply(c Cell, r float64) Cell {
	d := w.front - r
	var env float64
	switch {
	case d < -2.5:
		return c
	case d >= w.lag+0.5:
		return Cell{Open: true}
	case d < 0:
		env = w.amp * math.Exp(-(d*d)/1.5)
	default:
		env = max(w.amp*math.Exp(-d/(1.5*waveLambda)), waveFollow)
	}
	hgt := env * math.Cos(2*math.Pi*d/w.lambda)
	switch {
	case hgt > 0.2:
		i := min(int((hgt-0.2)/0.8*float64(len(crestRunes))), len(crestRunes)-1)
		return Cell{
			Rune:  crestRunes[i],
			Level: max(c.Level, 0.2+0.8*hgt),
			Glint: hgt * hgt,
		}
	case hgt < -0.55:
		return Cell{
			Rune:  '.',
			Level: max(c.Level, 0.1-0.2*hgt),
		}
	}
	return c
}

// Render computes the splash frame at elapsed time t for the given Scene.
//
// Phase 1 (0 -> OpenFrom): the elephant/TUSK block art fades in over a faint
// textured surface while a diagonal shimmer sweeps across the logo.
// Phase 2 (OpenFrom -> Duration): an expanding circular wave radiates from the
// center of the logo, washing it away and setting Open: true behind it to
// reveal the live TUI beneath.
func Render(t time.Duration, sc Scene) Frame {
	w, h := sc.W, sc.H
	f := newFrame(w, h)
	if w <= 0 || h <= 0 {
		return f
	}
	if t >= Duration {
		for y := range f {
			for x := range f[y] {
				f[y][x] = Cell{Open: true}
			}
		}
		return f
	}

	s := max(t, 0).Seconds()
	cx, cy := sc.center()
	// Distance from center to the farthest corner in aspect-corrected cells.
	maxDX := max(cx, float64(w-1)-cx)
	maxDY := max(cy, float64(h-1)-cy) * cellAspect
	rmax := math.Hypot(maxDX, maxDY) + 1.5

	tau := s - pulseStart
	tex := 0.08 + 0.07*smoothstep(0.28, s)
	if tau >= 0 {
		tex += 0.05 * math.Exp(-tau*3)
	}
	train := newWaveTrain(max(tau, 0), rmax)

	for y := range f {
		dy := (float64(y) - cy) * cellAspect
		for x := range f[y] {
			c := Cell{}
			if v := cellHash(x, y, 1); v%100 < 12 {
				c = Cell{
					Rune:  backdropRunes[int(v>>8)%len(backdropRunes)],
					Level: tex * (0.6 + 0.4*float64(v>>20&255)/255),
				}
			}
			if tau > 0 {
				c = train.apply(c, math.Hypot(float64(x)-cx, dy))
			}
			if c.Level <= minLevel {
				c = Cell{Open: c.Open}
			}
			f[y][x] = c
		}
	}

	renderArt(f, sc, train, s, cx, cy)
	return f
}

// renderArt composites the logo onto the frame with a fade-in and a diagonal
// shimmer sweep, then lets the expanding reveal wave wash it away.
func renderArt(f Frame, sc Scene, train waveTrain, s, cx, cy float64) {
	aw := 0
	for _, line := range sc.Art {
		aw = max(aw, len([]rune(line)))
	}
	if aw == 0 {
		return
	}
	x0, y0 := (sc.W-aw)/2, sc.Top
	up := smoothstep(fadeInEnd, s)

	// Diagonal shimmer band sweeping left-to-right across the logo.
	shimmerActive := s >= shimmerStart && s <= shimmerEnd
	shimmerPos := -1.0
	if shimmerActive {
		p := (s - shimmerStart) / (shimmerEnd - shimmerStart)
		shimmerPos = -0.2 + p*1.4
	}

	for dy, line := range sc.Art {
		for dx, r := range []rune(line) {
			x, y := x0+dx, y0+dy
			if y < 0 || y >= len(f) || x < 0 || x >= len(f[y]) || f[y][x].Open {
				continue
			}
			dist := math.Hypot(float64(x)-cx, (float64(y)-cy)*cellAspect)
			behind := train.front - dist
			level := up * (1 - smoothstep(train.lag, behind))
			under := f[y][x]

			if r == ' ' {
				// Keep backdrop specks from garbling the spaces inside the art.
				if under.Glint <= artCover {
					f[y][x].Level *= 1 - level
				}
				continue
			}
			if level <= minLevel || under.Glint > artCover || under.Level > level {
				continue
			}

			glint := 0.0
			if shimmerActive {
				// Normalized diagonal coordinate across the art box.
				u := (float64(dx) + float64(dy)*1.5) / float64(aw+len(sc.Art)*2)
				delta := (u - shimmerPos) / 0.12
				glint = math.Exp(-delta * delta)
			}
			f[y][x] = Cell{
				Rune:  r,
				Level: min(1, level+0.25*glint),
				Glint: glint,
			}
		}
	}
}
