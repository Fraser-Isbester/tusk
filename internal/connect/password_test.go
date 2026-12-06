package connect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

const secret = "s3cr3t-token-value"

var _ = Describe("runPasswordCommand", func() {
	run := func(script string, timeout time.Duration) (string, error) {
		return runPasswordCommand(context.Background(), []string{"sh", "-c", script}, timeout)
	}

	It("returns the first line of stdout", func() {
		pw, err := run("printf '"+secret+"\\nsecond line\\nthird\\n'", time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal(secret))
	})

	It("trims a trailing carriage return and nothing else", func() {
		pw, err := run("printf ' "+secret+" \\r\\n'", time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal(" " + secret + " "))
	})

	It("passes argv without a shell", func() {
		pw, err := runPasswordCommand(context.Background(), []string{"printf", "%s", "a b;$(echo x)"}, time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal("a b;$(echo x)"))
	})

	It("reports the exit status and how to investigate, nothing the command printed", func() {
		_, err := run("echo "+secret+"; echo 'stderr "+secret+"' >&2; exit 3", time.Second)
		Expect(err).To(MatchError(ContainSubstring(`password_command "sh"`)))
		Expect(err).To(MatchError(ContainSubstring("status 3")))
		Expect(err).To(MatchError(ContainSubstring("run it by hand")))
		Expect(err.Error()).NotTo(ContainSubstring(secret))
	})

	DescribeTable("never puts command output in an error",
		func(script string, leak string) {
			_, err := run(script, time.Second)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring(leak))
		},
		Entry("secret only on stderr", "echo "+secret+" >&2; exit 1", secret),
		Entry("multi-line stdout, failing", "echo line1-"+secret+"; echo line2-"+secret+"; exit 1", secret),
		Entry("multi-line stdout, second line", "printf '\\nhidden-"+secret+"\\n'", secret),
		Entry("short secret on stdout", "echo zq; exit 4", "zq"),
		Entry("short secret on stderr", "echo zq >&2; exit 4", "zq"),
		Entry("NUL in output", "printf 'ab\\000"+secret+"'", secret),
	)

	It("times out, names the command's own timeout, and kills it", func() {
		start := time.Now()
		_, err := run("echo partial "+secret+"; sleep 30", 300*time.Millisecond)
		Expect(err).To(MatchError(ContainSubstring("timed out after 300ms (password_command_timeout)")))
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})

	It("does not blame password_command_timeout when the caller's deadline expires first", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := runPasswordCommand(ctx, []string{"sleep", "30"}, 10*time.Second)
		Expect(err).To(MatchError(ContainSubstring("caller's context")))
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(err.Error()).NotTo(ContainSubstring("password_command_timeout"))
	})

	It("honors cancellation of the caller's context", func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(100 * time.Millisecond); cancel() }()
		_, err := runPasswordCommand(ctx, []string{"sleep", "30"}, 10*time.Second)
		Expect(err).To(MatchError(context.Canceled))
	})

	It("is not held open by a grandchild that keeps stdout when the command times out", func() {
		start := time.Now()
		_, err := run("sleep 30 & wait", 300*time.Millisecond)
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 10*time.Second))
	})

	It("accepts the output of a command that exited 0 while a grandchild still holds stdout", func() {
		start := time.Now()
		pw, err := run("echo "+secret+"; sleep 5 &", 10*time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal(secret))
		Expect(time.Since(start)).To(BeNumerically("<", 4*time.Second))
	})

	It("rejects oversized output without echoing it", func() {
		big := strings.Repeat("A", maxPasswordOutput+1)
		_, err := run("printf '%s' "+big, 5*time.Second)
		Expect(err).To(MatchError(ContainSubstring("output exceeds")))
		Expect(err.Error()).NotTo(ContainSubstring("AAAA"))
	})

	It("stops a command that never stops printing", func() {
		start := time.Now()
		_, err := run("yes", 10*time.Second)
		Expect(err).To(MatchError(ContainSubstring("output exceeds")))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})

	It("rejects an empty first line, even when later lines have content", func() {
		for _, script := range []string{"printf '\\n" + secret + "\\n'", "printf '\\r\\n" + secret + "\\n'", "true"} {
			_, err := run(script, time.Second)
			Expect(err).To(MatchError(ContainSubstring("first line of output is empty")), script)
			Expect(err.Error()).NotTo(ContainSubstring(secret))
		}
	})

	It("reports a missing program by name without the path error noise", func() {
		_, err := runPasswordCommand(context.Background(), []string{"/nonexistent/dir/tusk-no-such-cmd"}, time.Second)
		Expect(err).To(MatchError(ContainSubstring(`password_command "tusk-no-such-cmd"`)))
	})

	It("omits arguments, which may themselves be secrets, from errors", func() {
		_, err := runPasswordCommand(context.Background(),
			[]string{"sh", "-c", "exit 1", "--token=" + secret}, time.Second)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
	})
})

var _ = Describe("commandSource", func() {
	var (
		dir     string
		counter string
		clock   time.Time
	)

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		counter = filepath.Join(dir, "n")
		Expect(os.WriteFile(counter, nil, 0o600)).To(Succeed())
		clock = time.Unix(1_700_000_000, 0)
	})

	runs := func() int {
		GinkgoHelper()
		b, err := os.ReadFile(counter) //nolint:gosec // test-controlled temp path
		Expect(err).NotTo(HaveOccurred())
		return strings.Count(string(b), "x")
	}

	newSource := func(script string) *commandSource {
		return &commandSource{
			argv:    []string{"sh", "-c", "echo x >> " + counter + "; " + script},
			timeout: 5 * time.Second,
			backoff: 5 * time.Second,
			now:     func() time.Time { return clock },
		}
	}

	It("coalesces concurrent callers into one run", func() {
		s := newSource("sleep 0.4; echo shared-pw")
		var wg sync.WaitGroup
		results := make([]string, 8)
		for i := range results {
			wg.Add(1)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				pw, err := s.password(context.Background())
				Expect(err).NotTo(HaveOccurred())
				results[i] = pw
			}()
		}
		wg.Wait()
		Expect(runs()).To(Equal(1))
		for _, r := range results {
			Expect(r).To(Equal("shared-pw"))
		}
	})

	It("does not cache a success: each later call re-runs, so rotation works", func() {
		s := newSource("echo pw$(wc -l < " + counter + " | tr -d ' ')") // BSD wc pads the count
		for i := 1; i <= 3; i++ {
			pw, err := s.password(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(pw).To(Equal(fmt.Sprintf("pw%d", i)))
		}
		Expect(runs()).To(Equal(3))
	})

	It("replays a failure for the backoff instead of respawning, then retries", func() {
		s := newSource("exit 7")
		_, first := s.password(context.Background())
		Expect(first).To(MatchError(ContainSubstring("status 7")))
		for range 5 {
			_, err := s.password(context.Background())
			Expect(err).To(Equal(first))
		}
		Expect(runs()).To(Equal(1))

		clock = clock.Add(4 * time.Second)
		_, _ = s.password(context.Background())
		Expect(runs()).To(Equal(1), "still inside the backoff")

		clock = clock.Add(2 * time.Second)
		_, _ = s.password(context.Background())
		Expect(runs()).To(Equal(2))
	})

	It("recovers on the first success after a failure", func() {
		s := newSource("[ $(wc -l < " + counter + ") -gt 1 ] && echo ok || exit 1")
		_, err := s.password(context.Background())
		Expect(err).To(HaveOccurred())
		clock = clock.Add(time.Minute)
		pw, err := s.password(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal("ok"))
		pw, err = s.password(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal("ok"))
	})

	It("lets a waiter leave on its own context without failing the shared run", func() {
		s := newSource("sleep 0.5; echo late")
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := s.password(ctx)
		Expect(err).To(MatchError(context.DeadlineExceeded))

		pw, err := s.password(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal("late"))
		Expect(runs()).To(Equal(1), "the detached run was joined, not restarted")
	})
})

var _ = Describe("passwordSource", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("PGPASSWORD", "")
		GinkgoT().Setenv("PGPASSFILE", filepath.Join(home, ".pgpass"))
	})

	It("is nil for a plain profile, leaving the password to pgx", func() {
		Expect(passwordSource(config.Profile{User: "u"}, false)).To(BeNil())
	})

	It("applies the configured timeout", func() {
		src := passwordSource(config.Profile{
			PasswordCommand:        []string{"sleep", "5"},
			PasswordCommandTimeout: 200 * time.Millisecond,
		}, false)
		_, err := src(context.Background())
		Expect(err).To(MatchError(ContainSubstring("timed out after 200ms")))
	})

	Describe("pgpass for tunneled profiles", func() {
		BeforeEach(func() {
			Expect(os.WriteFile(filepath.Join(home, ".pgpass"),
				[]byte("db.internal:6432:app:monitor:tunnel-pw\ndb.internal:5432:app:monitor:default-port-pw\n"), 0o600)).To(Succeed())
		})
		tunnelProfile := func() config.Profile {
			return config.Profile{
				User: "monitor", Database: "app", PgpassHost: "db.internal",
				Connect: &config.ConnectConfig{Via: "exec", Command: []string{"x"}},
			}
		}

		It("looks up the logical host:port, defaulting the port to 5432", func() {
			pw, err := passwordSource(tunnelProfile(), true)(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(pw).To(Equal("default-port-pw"))

			p := tunnelProfile()
			p.PgpassPort = 6432
			pw, _ = passwordSource(p, true)(context.Background())
			Expect(pw).To(Equal("tunnel-pw"))
		})

		It("fails clearly, naming the entry sought, when no line matches", func() {
			p := tunnelProfile()
			p.PgpassHost = "other.internal"
			pw, err := passwordSource(p, true)(context.Background())
			Expect(pw).To(BeEmpty())
			Expect(err).To(MatchError(ContainSubstring("other.internal:5432:app:monitor")))
			Expect(err).To(MatchError(ContainSubstring("pgpass_host")))
		})

		It("fails the same way when there is no pgpass file at all", func() {
			Expect(os.Remove(filepath.Join(home, ".pgpass"))).To(Succeed())
			_, err := passwordSource(tunnelProfile(), true)(context.Background())
			Expect(err).To(MatchError(ContainSubstring("no pgpass entry matches")))
		})

		It("re-reads the file for each connection", func() {
			src := passwordSource(tunnelProfile(), true)
			Expect(os.WriteFile(filepath.Join(home, ".pgpass"), []byte("db.internal:5432:app:monitor:rotated\n"), 0o600)).To(Succeed())
			pw, _ := src(context.Background())
			Expect(pw).To(Equal("rotated"))
		})

		It("is skipped when the profile has a password or PGPASSWORD is set", func() {
			p := tunnelProfile()
			p.Password = "explicit"
			Expect(passwordSource(p, true)).To(BeNil())

			GinkgoT().Setenv("PGPASSWORD", "env")
			Expect(passwordSource(tunnelProfile(), true)).To(BeNil())
		})

		It("is not used by direct profiles", func() {
			Expect(passwordSource(tunnelProfile(), false)).To(BeNil())
		})
	})
})

var _ = Describe("Target", func() {
	It("never formats its DSN", func() {
		t := Target{DSN: "postgres://u:" + secret + "@h/db"}
		for _, s := range []string{fmt.Sprintf("%v", t), fmt.Sprintf("%+v", t), fmt.Sprintf("%#v", t), fmt.Sprintf("%s", t)} { //nolint:staticcheck // exercising %s
			Expect(s).NotTo(ContainSubstring(secret))
		}
	})

	It("rejects an invalid profile before doing anything", func() {
		_, _, err := Open(context.Background(), config.Profile{PasswordCommand: []string{"x"}, Password: "p"})
		Expect(err).To(MatchError(ContainSubstring("mutually exclusive")))
	})
})

var _ = Describe("unmet", func() {
	record := func() (func(string, ...int), *string) {
		var got string
		return func(m string, _ ...int) { got = m }, &got
	}

	It("fails, not skips, when the database is required", func() {
		fail, failed := record()
		skip, skipped := record()
		unmetWith(true, "trust auth", fail, skip)
		Expect(*failed).To(ContainSubstring("trust auth"))
		Expect(*skipped).To(BeEmpty())
	})

	It("skips when the database is optional", func() {
		fail, failed := record()
		skip, skipped := record()
		unmetWith(false, "trust auth", fail, skip)
		Expect(*skipped).To(Equal("trust auth"))
		Expect(*failed).To(BeEmpty())
	})
})
