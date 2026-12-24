package tui

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/tui/splash"
)

func drawSplashScreen(t *testing.T, w, h int) []string {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init sim screen: %v", err)
	}
	defer screen.Fini()
	screen.SetSize(w, h)

	s := NewSplash("v0.3.0")
	s.SetRect(0, 0, w, h)
	s.Draw(screen)
	screen.Show()

	rows := make([]string, h)
	for y := 0; y < h; y++ {
		var b strings.Builder
		for x := 0; x < w; x++ {
			c, _, _ := screen.Get(x, y)
			if c == "" {
				c = " "
			}
			b.WriteString(c)
		}
		rows[y] = b.String()
	}
	return rows
}

func TestSplashBigCentered(t *testing.T) {
	rows := drawSplashScreen(t, 100, 30)
	full := strings.Join(rows, "\n")
	if !strings.Contains(full, "PostgreSQL Monitor") {
		t.Fatalf("expected big elephant/tusk art on 100x30 screen, got:\n%s", full)
	}
	if !strings.Contains(full, "v0.3.0") {
		t.Fatalf("expected version string on splash screen")
	}
}

func TestSplashFallsBackToSmall(t *testing.T) {
	rows := drawSplashScreen(t, 40, 12)
	full := strings.Join(rows, "\n")
	if strings.Contains(full, "PostgreSQL Monitor") {
		t.Fatalf("did not expect big art on 40x12 screen")
	}
	if !strings.Contains(full, "v0.3.0") {
		t.Fatalf("expected version string on small splash screen")
	}
}

func TestSplashTinyScreenDoesNotPanic(t *testing.T) {
	drawSplashScreen(t, 10, 2)
	drawSplashScreen(t, 1, 1)
}

// splashRig draws an animated splash over a '#' test pattern at controlled times.
type splashRig struct {
	*Splash
	screen tcell.SimulationScreen
	clock  time.Time
	w, h   int
}

func newSplashRig(t *testing.T, w, h int) *splashRig {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init sim screen: %v", err)
	}
	t.Cleanup(screen.Fini)
	screen.SetSize(w, h)

	r := &splashRig{
		Splash: NewSplash("v0.3.0"),
		screen: screen,
		clock:  time.Unix(1000, 0),
		w:      w,
		h:      h,
	}
	r.SetRect(0, 0, w, h)
	r.Animate()
	r.anim.now = func() time.Time { return r.clock }
	return r
}

func (r *splashRig) drawAfter(d time.Duration) string {
	r.clock = r.clock.Add(d)
	for y := range r.h {
		for x := range r.w {
			r.screen.SetContent(x, y, '#', nil, tcell.StyleDefault)
		}
	}
	r.Draw(r.screen)
	var b strings.Builder
	for y := range r.h {
		for x := range r.w {
			c, _, _ := r.screen.Get(x, y)
			b.WriteString(c)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestSplashAnimationStartsAtFirstDraw(t *testing.T) {
	r := newSplashRig(t, 100, 30)
	r.clock = r.clock.Add(time.Hour)

	first := r.drawAfter(0)
	if r.Ready() {
		t.Fatalf("time before first draw should not advance animation")
	}
	if !strings.Contains(first, "Version v0.3.0") {
		t.Fatalf("expected version on first draw")
	}
	if strings.Contains(first, "#") {
		t.Fatalf("expected underlying page to be hidden on first draw")
	}
}

func TestSplashRevealUncoversUnderlyingCells(t *testing.T) {
	const opening = splash.Duration - splash.OpenFrom
	r := newSplashRig(t, 100, 30)
	r.drawAfter(0)
	r.drawAfter(splash.OpenFrom)
	if !r.Ready() {
		t.Fatalf("expected Ready() at OpenFrom")
	}
	r.Reveal()

	rows := strings.Split(r.drawAfter(opening/2), "\n")
	mid := []rune(rows[14])
	rev := []rune(rows[layoutSplash(100, 30).rev])
	if mid[50] != '#' {
		t.Fatalf("expected center to be open ('#'), got %q", mid[50])
	}
	if mid[0] == '#' {
		t.Fatalf("expected left edge to still be covered at mid-reveal")
	}
	if rev[50] != '#' {
		t.Fatalf("expected version row center to be uncovered ('#'), got %q", rev[50])
	}
	if r.Revealed() {
		t.Fatalf("did not expect Revealed() at mid-reveal")
	}

	last := r.drawAfter(opening / 2)
	want := strings.Repeat(strings.Repeat("#", 100)+"\n", 30)
	if last != want {
		t.Fatalf("expected entire underlying '#' pattern to be revealed at Duration")
	}
	if !r.Revealed() {
		t.Fatalf("expected Revealed() at Duration")
	}
}

func TestSplashStartAnimationCallsRedrawAndDone(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init sim screen: %v", err)
	}
	defer screen.Fini()
	screen.SetSize(80, 24)

	var redraws atomic.Int32
	doneCh := make(chan struct{})
	var doneCount atomic.Int32

	s := NewSplash("v0.3.0")
	s.SetRect(0, 0, 80, 24)
	s.StartAnimation(SplashDuration,
		func() { redraws.Add(1) },
		func() {
			doneCount.Add(1)
			close(doneCh)
		},
	)
	defer s.Stop()

	// Use a controllable clock so the test completes quickly without waiting 1.4s.
	var offsetNanos atomic.Int64
	base := time.Unix(2000, 0)
	s.anim.now = func() time.Time {
		return base.Add(time.Duration(offsetNanos.Load()))
	}

	// First draw starts the ticker.
	s.Draw(screen)
	// Advance clock past Duration so the next tick finishes cleanly.
	offsetNanos.Store(int64(splash.Duration + time.Millisecond))

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for StartAnimation done callback")
	}

	if redraws.Load() == 0 {
		t.Fatalf("expected at least one redraw callback")
	}
	if doneCount.Load() != 1 {
		t.Fatalf("expected done callback exactly once, got %d", doneCount.Load())
	}
}

func TestSplashHonorsConfiguredDuration(t *testing.T) {
	for _, d := range []time.Duration{600 * time.Millisecond, 1200 * time.Millisecond, 10 * time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			r := newSplashRig(t, 100, 30)
			r.StartAnimation(d, nil, nil)
			r.anim.now = func() time.Time { return r.clock }

			r.drawAfter(0)
			if r.drawAfter(d - 20*time.Millisecond); r.Revealed() {
				t.Fatalf("revealed before the configured %s", d)
			}
			r.drawAfter(20 * time.Millisecond)
			if !r.Revealed() {
				t.Fatalf("not revealed after the configured %s", d)
			}
		})
	}
}

func TestSplashHoldsForRevealAtScaledDuration(t *testing.T) {
	const d = 2 * splash.Duration
	r := newSplashRig(t, 60, 20)
	r.StartAnimation(d, nil, nil)
	r.anim.now = func() time.Time { return r.clock }
	r.anim.revealing = false

	r.drawAfter(0)
	r.drawAfter(time.Minute)
	r.Reveal()
	r.drawAfter(d - 2*splash.OpenFrom - 20*time.Millisecond)
	if r.Revealed() {
		t.Fatalf("the reveal must play in full after a hold")
	}
	r.drawAfter(20 * time.Millisecond)
	if !r.Revealed() {
		t.Fatalf("expected Revealed() once the reveal played")
	}
}
