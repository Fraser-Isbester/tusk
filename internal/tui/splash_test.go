package tui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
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
			r, _, _, _ := screen.GetContent(x, y)
			if r == 0 {
				r = ' '
			}
			b.WriteRune(r)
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
