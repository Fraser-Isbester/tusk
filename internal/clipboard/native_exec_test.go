package clipboard_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/clipboard"
)

// These specs run the real process path against a stand-in xclip script:
// text on stdin, fixed arguments, no shell, and a timeout.
var _ = Describe("the native tool process", func() {
	var dir, out string

	install := func(script string) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(dir, "xclip"), []byte("#!/bin/sh\n"+script), 0o700)).To(Succeed()) //nolint:gosec // test stand-in, must be executable
	}

	env := func() clipboard.Env {
		return clipboard.Env{
			GOOS:   "linux",
			Getenv: func(k string) string { return map[string]string{"DISPLAY": ":0"}[k] },
			LookPath: func(name string) (string, error) {
				p := filepath.Join(dir, name)
				if _, err := os.Stat(p); err != nil {
					return "", err
				}
				return p, nil
			},
		}
	}

	// Specs that expect the tool to finish give it far longer than the
	// production bound: on a loaded -race run, starting sh and cat alone can
	// take seconds.
	patient := func() clipboard.Env {
		e := env()
		e.Timeout = time.Minute
		return e
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("needs /bin/sh")
		}
		dir = GinkgoT().TempDir()
		out = filepath.Join(dir, "captured")
	})

	It("feeds the sanitized text on stdin and passes fixed arguments", func() {
		install(`printf '%s\n' "$@" > '` + out + `.args'; cat > '` + out + `'`)
		c := clipboard.Select(clipboard.Native, patient(), nil).Clipboard
		Expect(c.Copy("SELECT '; rm -rf /' \x1b[0m $(touch pwned)")).To(Succeed())

		got, err := os.ReadFile(out) //nolint:gosec // path is under the spec's temp dir
		Expect(err).NotTo(HaveOccurred())
		Expect(string(got)).To(Equal("SELECT '; rm -rf /' [0m $(touch pwned)"))
		args, err := os.ReadFile(out + ".args") //nolint:gosec // path is under the spec's temp dir
		Expect(err).NotTo(HaveOccurred())
		Expect(string(args)).To(Equal("-selection\nclipboard\n"))
		Expect(filepath.Join(dir, "pwned")).NotTo(BeAnExistingFile(), "the text is data, never a command")
	})

	It("does not wait for a background process the tool leaves serving the selection", func() {
		// The subshell reaps the sleep, so a copy that waited for it would
		// find the pid gone rather than a zombie.
		install(`cat > '` + out + `'; ( sleep 60 & echo $! > '` + out + `.pid'; wait ) & exit 0`)
		c := clipboard.Select(clipboard.Native, patient(), nil).Clipboard
		Expect(c.Copy("x")).To(Succeed())

		var child *os.Process
		Eventually(func() error {
			b, err := os.ReadFile(out + ".pid") //nolint:gosec // path is under the spec's temp dir
			if err != nil {
				return err
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				return err
			}
			child, err = os.FindProcess(pid)
			return err
		}).WithTimeout(30 * time.Second).Should(Succeed())
		DeferCleanup(func() { _ = child.Kill() })
		Expect(child.Signal(syscall.Signal(0))).To(Succeed(), "the copy returned only after the background process exited")
	})

	It("reports a failing tool", func() {
		install(`cat >/dev/null; exit 3`)
		c := clipboard.Select(clipboard.Native, env(), nil).Clipboard
		Expect(c.Copy("x")).To(MatchError(ContainSubstring("xclip")))
	})

	It("gives up on a tool that hangs", func() {
		install(`exec sleep 30`)
		c := clipboard.Select(clipboard.Native, env(), nil).Clipboard
		start := time.Now()
		Expect(c.Copy("x")).To(MatchError(ContainSubstring("timed out")))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})
})
