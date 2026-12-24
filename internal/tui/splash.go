package tui

import (
	"fmt"
	"math"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/tui/splash"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// SplashDuration is the default length of the animated splash from its first draw.
const SplashDuration = splash.Duration

// minSplashLevel is the brightness below which a cell is left blank.
const minSplashLevel = 0.02

// LogoBig is the elephant + TUSK block-art logo shown on startup when the
// terminal is wide and tall enough.
var LogoBig = []string{
	`  ▄▄█████▄▄       ████████╗██╗   ██╗███████╗██╗  ██╗`,
	`▄██▀     ▀██▄     ╚══██╔══╝██║   ██║██╔════╝██║ ██╔╝`,
	`███  ● ●  ███        ██║   ██║   ██║███████╗█████╔╝ `,
	`▀██▄ ▄█▄ ▄██▀        ██║   ██║   ██║╚════██║██╔═██╗ `,
	` ▀▄▀ ███ ▀▄▀         ██║   ╚██████╔╝███████║██║  ██╗`,
	`  ▀  ▀█▀  ▀          ╚═╝    ╚═════╝ ╚══════╝╚═╝  ╚═╝`,
	`                     PostgreSQL Monitor & Copilot   `,
}

// LogoSmall is the compact block-art fallback for smaller terminals.
var LogoSmall = []string{
	`████████╗██╗   ██╗███████╗██╗  ██╗`,
	`╚══██╔══╝██║   ██║██╔════╝██║ ██╔╝`,
	`   ██║   ██║   ██║███████╗█████╔╝ `,
	`   ██║   ██║   ██║╚════██║██╔═██╗ `,
	`   ██║   ╚██████╔╝███████║██║  ██╗`,
	`   ╚═╝    ╚═════╝ ╚══════╝╚═╝  ╚═╝`,
}

type splashAnim struct {
	mu        sync.Mutex
	duration  time.Duration // real time the whole animation takes
	now       func() time.Time
	start     time.Time
	elapsed   time.Duration
	revealing bool
	started   bool
	stopped   bool
	stopCh    chan struct{}
	redraw    func()
	done      func()
	doneOnce  sync.Once
}

func (a *splashAnim) tick() (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.now()
	firstDraw := false
	if a.start.IsZero() {
		a.start = now
		firstDraw = true
	}
	a.elapsed = a.timeline(now)
	if !a.revealing && a.elapsed > splash.OpenFrom {
		a.start = now.Add(-scaleDuration(splash.OpenFrom, a.duration, splash.Duration))
		a.elapsed = splash.OpenFrom
	}
	return a.elapsed, firstDraw
}

// timeline is the position at now on the package splash timeline, which is
// stretched or squeezed to last a.duration. The caller holds a.mu.
func (a *splashAnim) timeline(now time.Time) time.Duration {
	return scaleDuration(now.Sub(a.start), splash.Duration, a.duration)
}

// scaleDuration is d * num / den, in floating point because the product of two
// durations of a few seconds overflows int64 nanoseconds.
func scaleDuration(d, num, den time.Duration) time.Duration {
	return time.Duration(math.Round(float64(d) * float64(num) / float64(den)))
}

func (a *splashAnim) startLoop() {
	a.mu.Lock()
	if a.started || a.stopped || a.redraw == nil {
		a.mu.Unlock()
		return
	}
	a.started = true
	stopCh := a.stopCh
	redraw := a.redraw
	a.mu.Unlock()

	go func() {
		ticker := time.NewTicker(splash.FrameInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				a.mu.Lock()
				stopped := a.stopped
				revealed := !a.start.IsZero() && a.timeline(a.now()) >= splash.Duration && a.revealing
				a.mu.Unlock()
				if stopped {
					return
				}
				redraw()
				if revealed {
					a.finish()
					return
				}
			}
		}
	}()
}

func (a *splashAnim) finish() {
	a.doneOnce.Do(func() {
		if a.done != nil {
			a.done()
		}
	})
}

func (a *splashAnim) stop() {
	a.mu.Lock()
	if !a.stopped {
		a.stopped = true
		close(a.stopCh)
	}
	a.mu.Unlock()
}

// Splash renders the centered elephant/tusk startup splash screen in either
// still or animated mode.
type Splash struct {
	*tview.Box
	version string
	anim    *splashAnim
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

// Animate enables animated mode without starting a background ticker; callers
// drive redraws themselves and call Reveal once the page beneath is ready.
func (s *Splash) Animate() {
	s.anim = &splashAnim{
		duration: SplashDuration,
		now:      time.Now,
		stopCh:   make(chan struct{}),
	}
}

// StartAnimation enables animated mode and starts a 30fps redraw loop on the
// first Draw. The whole animation takes duration, or SplashDuration when it is
// not positive. redraw is called on each frame and done is called once when the
// reveal completes.
func (s *Splash) StartAnimation(duration time.Duration, redraw func(), done func()) {
	if duration <= 0 {
		duration = SplashDuration
	}
	s.anim = &splashAnim{
		duration:  duration,
		now:       time.Now,
		revealing: true,
		stopCh:    make(chan struct{}),
		redraw:    redraw,
		done:      done,
	}
}

// Stop halts any running animation ticker without calling done.
func (s *Splash) Stop() {
	if s.anim != nil {
		s.anim.stop()
	}
}

// Ready reports whether the animation has reached the reveal phase.
func (s *Splash) Ready() bool {
	if s.anim == nil {
		return true
	}
	s.anim.mu.Lock()
	defer s.anim.mu.Unlock()
	return s.anim.elapsed >= splash.OpenFrom
}

// Reveal allows the animation to uncover the page beneath the splash.
func (s *Splash) Reveal() {
	if s.anim == nil {
		return
	}
	s.anim.mu.Lock()
	s.anim.revealing = true
	s.anim.mu.Unlock()
}

// Revealed reports whether the splash has completely opened to the page beneath.
func (s *Splash) Revealed() bool {
	if s.anim == nil {
		return true
	}
	s.anim.mu.Lock()
	defer s.anim.mu.Unlock()
	return s.anim.revealing && s.anim.elapsed >= splash.Duration
}

// Draw renders the splash art and version, either still or animated.
func (s *Splash) Draw(screen tcell.Screen) {
	if _, _, w, h := s.GetRect(); w <= 0 || h <= 0 {
		return
	}
	if s.anim != nil {
		s.drawAnimated(screen)
		return
	}
	s.drawStill(screen)
}

func (s *Splash) drawStill(screen tcell.Screen) {
	s.DrawForSubclass(screen, s)
	x, y, w, h := s.GetInnerRect()
	if w <= 0 || h <= 0 {
		return
	}
	l := layoutSplash(w, h)
	for i, line := range l.art {
		tview.Print(screen, "[::b]"+line,
			x, y+l.top+i, w, tview.AlignCenter, theme.ColorLogo)
	}
	s.drawVersion(screen, l.rev)
}

func (s *Splash) drawAnimated(screen tcell.Screen) {
	x, y, w, h := s.GetRect()
	elapsed, firstDraw := s.anim.tick()
	if firstDraw {
		s.anim.startLoop()
	}
	l := layoutSplash(w, h)
	frame := splash.Render(elapsed, splash.Scene{W: w, H: h, Art: l.art, Top: l.top})
	p := splashPalette{
		bg:   s.GetBackgroundColor(),
		fg:   theme.ColorValue,
		logo: theme.ColorLogo,
	}
	for dy, row := range frame {
		for dx, c := range row {
			if !c.Open {
				p.set(screen, x+dx, y+dy, c)
			}
		}
	}
	s.drawVersionAround(screen, l.rev, frame)
}

func (s *Splash) drawVersion(screen tcell.Screen, row int) {
	if s.version == "" {
		return
	}
	x, y, w, _ := s.GetRect()
	rev := fmt.Sprintf("[#808080]Version [white::b]%s[-]", s.version)
	tview.Print(screen, rev, x, y+row, w, tview.AlignCenter, tcell.ColorDefault)
}

// drawVersionAround draws the version string except on cells that are already
// Open or covered by a bright wave crest.
func (s *Splash) drawVersionAround(screen tcell.Screen, row int, frame splash.Frame) {
	if s.version == "" || row < 0 || row >= len(frame) {
		return
	}
	type kept struct {
		x     int
		str   string
		style tcell.Style
	}
	x, y, _, _ := s.GetRect()
	var keep []kept
	for dx, c := range frame[row] {
		if c.Open || c.Glint > 0 {
			str, style, _ := screen.Get(x+dx, y+row)
			keep = append(keep, kept{x: x + dx, str: str, style: style})
		}
	}
	s.drawVersion(screen, row)
	for _, b := range keep {
		screen.Put(b.x, y+row, b.str, b.style)
	}
}

type splashPalette struct {
	bg, fg, logo tcell.Color
}

func (p splashPalette) set(s tcell.Screen, x, y int, c splash.Cell) {
	st := tcell.StyleDefault.Background(p.bg)
	if c.Rune == 0 || c.Level <= minSplashLevel {
		s.SetContent(x, y, ' ', nil, st)
		return
	}
	if r, _, _ := p.logo.RGB(); r < 0 {
		s.SetContent(x, y, c.Rune, nil, st.Foreground(p.logo).Dim(c.Level < 0.5).Bold(c.Level > 0.8))
		return
	}
	target := p.logo
	if r, _, _ := p.fg.RGB(); r >= 0 && c.Glint > 0 {
		target = blendColor(p.logo, p.fg, c.Glint)
	}
	fg := blendColor(p.bg, target, c.Level)
	s.SetContent(x, y, c.Rune, nil, st.Foreground(fg).Bold(c.Level > 0.8))
}

func blendColor(a, b tcell.Color, by float64) tcell.Color {
	by = min(max(by, 0), 1)
	ar, ag, ab := a.RGB()
	br, bg, bb := b.RGB()
	mix := func(p, q int32) int32 {
		p, q = max(p, 0), max(q, 0)
		return p + int32(float64(q-p)*by)
	}
	return tcell.NewRGBColor(mix(ar, br), mix(ag, bg), mix(ab, bb))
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
