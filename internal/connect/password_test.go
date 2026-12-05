package connect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

	It("returns trimmed stdout", func() {
		pw, err := run("printf '  "+secret+"\\n\\n'", time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal(secret))
	})

	It("passes argv without a shell", func() {
		pw, err := runPasswordCommand(context.Background(), []string{"printf", "%s", "a b;$(echo x)"}, time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).To(Equal("a b;$(echo x)"))
	})

	It("surfaces a non-zero exit with the stderr tail but not stdout", func() {
		_, err := run("echo "+secret+"; echo 'token service unavailable' >&2; exit 3", time.Second)
		Expect(err).To(MatchError(ContainSubstring("exit status 3")))
		Expect(err).To(MatchError(ContainSubstring("token service unavailable")))
		Expect(err.Error()).NotTo(ContainSubstring(secret))
	})

	It("masks the password if the program also writes it to stderr", func() {
		_, err := run("echo "+secret+"; echo \"bad token "+secret+"\" >&2; exit 1", time.Second)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(err.Error()).To(ContainSubstring("[redacted]"))
	})

	It("keeps only the tail of long stderr, on one line", func() {
		_, err := run("i=0; while [ $i -lt 300 ]; do echo \"noise line $i\" >&2; i=$((i+1)); done; echo END >&2; exit 2", time.Second)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(HaveSuffix("END"))
		Expect(err.Error()).NotTo(ContainSubstring("noise line 0 "))
		Expect(err.Error()).NotTo(ContainSubstring("\n"))
		Expect(len(err.Error())).To(BeNumerically("<", 600))
	})

	It("times out and kills the command", func() {
		start := time.Now()
		_, err := run("echo partial "+secret+"; sleep 30", 300*time.Millisecond)
		Expect(err).To(MatchError(ContainSubstring("timed out after 300ms")))
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})

	It("is not held open by a grandchild that keeps stdout", func() {
		start := time.Now()
		_, err := run("sleep 30 & wait", 300*time.Millisecond)
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 10*time.Second))
	})

	It("honors cancellation of the caller's context", func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(100 * time.Millisecond); cancel() }()
		_, err := runPasswordCommand(ctx, []string{"sleep", "30"}, 10*time.Second)
		Expect(err).To(MatchError(ContainSubstring("canceled")))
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

	It("rejects empty output", func() {
		_, err := run("printf '  \\n'; echo 'no creds' >&2", time.Second)
		Expect(err).To(MatchError(ContainSubstring("produced no output")))
		Expect(err).To(MatchError(ContainSubstring("no creds")))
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

	It("rejects NUL bytes, which Postgres cannot accept", func() {
		_, err := run("printf 'ab\\000cd'", time.Second)
		Expect(err).To(MatchError(ContainSubstring("NUL")))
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

	writeConfig := func(mode os.FileMode) {
		GinkgoHelper()
		path := filepath.Join(home, ".config", "tusk", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("profiles: {}\n"), mode)).To(Succeed())
		Expect(os.Chmod(path, mode)).To(Succeed())
	}

	It("is nil for a plain profile, leaving the password to pgx", func() {
		src, err := passwordSource(config.Profile{User: "u"}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(src).To(BeNil())
	})

	It("re-runs the command on every call", func() {
		writeConfig(0o600)
		counter := filepath.Join(home, "n")
		Expect(os.WriteFile(counter, nil, 0o600)).To(Succeed())
		src, err := passwordSource(config.Profile{
			PasswordCommand: []string{"sh", "-c", "echo x >> " + counter + "; echo pw$(wc -l < " + counter + ")"},
		}, false)
		Expect(err).NotTo(HaveOccurred())
		for i := 1; i <= 3; i++ {
			pw, err := src(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(pw).To(Equal(fmt.Sprintf("pw%d", i)))
		}
	})

	It("refuses to run from a group- or world-writable config, at startup and later", func() {
		writeConfig(0o666)
		_, err := passwordSource(config.Profile{PasswordCommand: []string{"true"}}, false)
		Expect(err).To(MatchError(config.ErrConfigWritable))

		writeConfig(0o600)
		src, err := passwordSource(config.Profile{PasswordCommand: []string{"echo", "pw"}}, false)
		Expect(err).NotTo(HaveOccurred())
		_, err = src(context.Background())
		Expect(err).NotTo(HaveOccurred())

		writeConfig(0o620)
		_, err = src(context.Background())
		Expect(err).To(MatchError(config.ErrConfigWritable))
	})

	It("applies the default and configured timeouts", func() {
		writeConfig(0o600)
		src, err := passwordSource(config.Profile{
			PasswordCommand:        []string{"sleep", "5"},
			PasswordCommandTimeout: 200 * time.Millisecond,
		}, false)
		Expect(err).NotTo(HaveOccurred())
		_, err = src(context.Background())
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
			src, err := passwordSource(tunnelProfile(), true)
			Expect(err).NotTo(HaveOccurred())
			pw, err := src(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(pw).To(Equal("default-port-pw"))

			p := tunnelProfile()
			p.PgpassPort = 6432
			src, _ = passwordSource(p, true)
			pw, _ = src(context.Background())
			Expect(pw).To(Equal("tunnel-pw"))
		})

		It("returns empty (no opinion) when no entry matches", func() {
			p := tunnelProfile()
			p.PgpassHost = "other.internal"
			src, _ := passwordSource(p, true)
			pw, err := src(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(pw).To(BeEmpty())
		})

		It("re-reads the file for each connection", func() {
			src, _ := passwordSource(tunnelProfile(), true)
			Expect(os.WriteFile(filepath.Join(home, ".pgpass"), []byte("db.internal:5432:app:monitor:rotated\n"), 0o600)).To(Succeed())
			pw, _ := src(context.Background())
			Expect(pw).To(Equal("rotated"))
		})

		It("is skipped when the profile has a password or PGPASSWORD is set", func() {
			p := tunnelProfile()
			p.Password = "explicit"
			src, _ := passwordSource(p, true)
			Expect(src).To(BeNil())

			GinkgoT().Setenv("PGPASSWORD", "env")
			src, _ = passwordSource(tunnelProfile(), true)
			Expect(src).To(BeNil())
		})

		It("is not used by direct profiles", func() {
			src, _ := passwordSource(tunnelProfile(), false)
			Expect(src).To(BeNil())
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
