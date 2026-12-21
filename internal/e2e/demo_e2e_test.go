//go:build e2e

package e2e

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(Main(m))
}

func TestDemoQueriesGolden(t *testing.T) {
	h := Start(t, Options{})
	h.WaitFor("queries(")
	h.WaitFor("4201")
	h.Press("p")
	h.WaitFor("PAUSED")
	h.Golden("queries_demo")
}

func TestDemoBlockingGolden(t *testing.T) {
	h := Start(t, Options{})
	h.WaitFor("queries(")
	h.WaitFor("4201")

	h.Send(":blocking\n")
	h.WaitFor("blocking(")
	h.WaitFor("4301")
	h.Press("p")
	h.WaitFor("PAUSED")
	h.Golden("blocking_demo")
}

func TestDemoAgentDrawerGolden(t *testing.T) {
	h := Start(t, Options{})
	h.WaitFor("queries(")
	h.WaitFor("4201")
	h.Press("p")
	h.WaitFor("PAUSED")

	h.Press("Ctrl-Y")
	h.WaitFor("Agent")
	h.Golden("agent_drawer_demo")
}
