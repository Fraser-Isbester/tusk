package splash

import (
	"reflect"
	"testing"
	"time"
)

var testArt = []string{
	"████████╗██╗   ██╗███████╗██╗  ██╗",
	"╚══██╔══╝██║   ██║██╔════╝██║ ██╔╝",
	"   ██║   ██║   ██║███████╗█████╔╝ ",
}

func countOpen(f Frame) (open, total int) {
	for _, row := range f {
		for _, c := range row {
			total++
			if c.Open {
				open++
			}
		}
	}
	return open, total
}

func TestRenderProgressionAndReveal(t *testing.T) {
	sc := Scene{W: 80, H: 24, Art: testArt, Top: 10}

	// Early frame: nothing open yet, logo cells present after fade-in starts.
	fEarly := Render(250*time.Millisecond, sc)
	open, total := countOpen(fEarly)
	if open != 0 {
		t.Fatalf("expected 0 open cells at 250ms, got %d/%d", open, total)
	}
	hasLogo := false
	for _, row := range fEarly {
		for _, c := range row {
			if c.Rune == '█' && c.Level > 0.5 {
				hasLogo = true
				break
			}
		}
	}
	if !hasLogo {
		t.Fatalf("expected visible logo cells at 250ms")
	}

	// Shimmer phase: some logo cells should have Glint > 0.
	fShimmer := Render(400*time.Millisecond, sc)
	hasGlint := false
	for _, row := range fShimmer {
		for _, c := range row {
			if c.Rune == '█' && c.Glint > 0.3 {
				hasGlint = true
				break
			}
		}
	}
	if !hasGlint {
		t.Fatalf("expected shimmer glint on logo cells at 400ms")
	}

	// Mid-reveal: center is open, corners are still covered.
	midReveal := OpenFrom + (Duration-OpenFrom)/2
	fMid := Render(midReveal, sc)
	openMid, _ := countOpen(fMid)
	if openMid == 0 || openMid == total {
		t.Fatalf("expected partial reveal at %v, got %d/%d open", midReveal, openMid, total)
	}
	if !fMid[11][40].Open {
		t.Fatalf("expected center cell to be open at %v", midReveal)
	}
	if fMid[0][0].Open {
		t.Fatalf("expected corner cell (0,0) to still be covered at %v", midReveal)
	}

	// At Duration: 100% of cells must be Open.
	fEnd := Render(Duration, sc)
	openEnd, _ := countOpen(fEnd)
	if openEnd != total {
		t.Fatalf("expected all %d cells open at Duration (%v), got %d", total, Duration, openEnd)
	}
}

func TestRenderDeterministic(t *testing.T) {
	sc := Scene{W: 60, H: 20, Art: testArt, Top: 8}
	a := Render(500*time.Millisecond, sc)
	b := Render(500*time.Millisecond, sc)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("Render is not deterministic")
	}
}

func TestRenderArbitrarySizes(t *testing.T) {
	sizes := [][2]int{
		{0, 0},
		{1, 1},
		{10, 2},
		{40, 12},
		{120, 40},
		{250, 70},
	}
	times := []time.Duration{
		-10 * time.Millisecond,
		0,
		200 * time.Millisecond,
		OpenFrom,
		OpenFrom + (Duration-OpenFrom)/2,
		Duration,
		Duration + time.Second,
	}
	for _, sz := range sizes {
		sc := Scene{W: sz[0], H: sz[1], Art: testArt, Top: sz[1] / 3}
		for _, ts := range times {
			f := Render(ts, sc)
			if len(f) != sz[1] {
				t.Fatalf("size %v at %v: got height %d", sz, ts, len(f))
			}
			for y, row := range f {
				if len(row) != sz[0] {
					t.Fatalf("size %v at %v row %d: got width %d", sz, ts, y, len(row))
				}
			}
		}
	}
}
