//go:build !windows

package config_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

type fakeInfo struct {
	mode fs.FileMode
	uid  uint32
}

func (f fakeInfo) Name() string       { return "x" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid} }

var _ = Describe("config trust check in Load", func() {
	const (
		passwordCmd = "profiles:\n  p:\n    password_command: [\"true\"]\n" //nolint:gosec // test fixture, not a credential
		execVia     = "profiles:\n  p:\n    connect: {via: exec, command: [\"true\"]}\n"
		execCmdOnly = "profiles:\n  p:\n    connect: {command: [\"true\"]}\n"
		plain       = "profiles:\n  p:\n    host: db\n    password: x\n  q:\n    connect: {via: kube-port-forward, target: svc/pg}\n"
	)

	var home, dir, path string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		isolateLibpqEnv(home)
		dir = filepath.Join(home, ".config", "tusk")
		path = filepath.Join(dir, "config.yaml")
	})

	write := func(body string, fileMode, dirMode os.FileMode) {
		GinkgoHelper()
		writeFile(path, body, fileMode)
		Expect(os.Chmod(dir, dirMode)).To(Succeed())
	}

	DescribeTable("accepts an owner-only file",
		func(body string) {
			write(body, 0o600, 0o700)
			_, err := config.Load()
			Expect(err).NotTo(HaveOccurred())
		},
		Entry("password_command", passwordCmd),
		Entry("exec via", execVia),
		Entry("connect.command", execCmdOnly),
	)

	DescribeTable("accepts world-readable but not writable",
		func(fileMode, dirMode os.FileMode) {
			write(passwordCmd, fileMode, dirMode)
			_, err := config.Load()
			Expect(err).NotTo(HaveOccurred())
		},
		Entry("0644 in 0755", os.FileMode(0o644), os.FileMode(0o755)),
		Entry("0640 in 0750", os.FileMode(0o640), os.FileMode(0o750)),
	)

	DescribeTable("refuses a file writable by group or others, with the exact fix",
		func(body string, fileMode os.FileMode) {
			write(body, fileMode, 0o700)
			_, err := config.Load()
			Expect(err).To(MatchError(config.ErrUntrustedConfig))
			Expect(err).To(MatchError(ContainSubstring(path)))
			Expect(err).To(MatchError(ContainSubstring("chmod go-w " + path)))
		},
		Entry("password_command 0664 (no private-group exception)", passwordCmd, os.FileMode(0o664)),
		Entry("password_command 0620", passwordCmd, os.FileMode(0o620)),
		Entry("password_command 0602", passwordCmd, os.FileMode(0o602)),
		Entry("exec via 0666", execVia, os.FileMode(0o666)),
		Entry("connect.command 0666", execCmdOnly, os.FileMode(0o666)),
	)

	It("refuses a group-writable parent directory and names it", func() {
		write(passwordCmd, 0o600, 0o770)
		_, err := config.Load()
		Expect(err).To(MatchError(config.ErrUntrustedConfig))
		Expect(err).To(MatchError(ContainSubstring(dir)))
		Expect(err).To(MatchError(ContainSubstring("chmod go-w " + dir)))
	})

	It("accepts a sticky world-writable parent directory", func() {
		write(passwordCmd, 0o600, 0o777|os.ModeSticky)
		_, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
	})

	It("judges the file that was actually read, following a symlink to its target", func() {
		target := filepath.Join(home, "real.yaml")
		writeFile(target, passwordCmd, 0o666)
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(os.Symlink(target, path)).To(Succeed())
		_, err := config.Load()
		Expect(err).To(MatchError(config.ErrUntrustedConfig))
	})

	It("does not apply to configs that run no program from the file", func() {
		write(plain, 0o666, 0o777)
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Profiles).To(HaveLen(2))
	})

	It("still reports a parse error before any trust question", func() {
		write("profiles: [not, a, map]\n", 0o666, 0o700)
		_, err := config.Load()
		Expect(err).To(MatchError(ContainSubstring("parsing config")))
	})

	It("falls back to the environment when there is no file", func() {
		_, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
	})
})

var _ = Describe("TrustViolation ownership", func() {
	file := func(uid uint32, mode fs.FileMode) fakeInfo { return fakeInfo{mode: mode, uid: uid} }

	It("accepts the effective user and root", func() {
		Expect(config.TrustViolation(file(1000, 0o600), "/c", false, 1000)).To(BeEmpty())
		Expect(config.TrustViolation(file(0, 0o644), "/c", false, 1000)).To(BeEmpty())
	})

	It("refuses any other owner and says how to fix it", func() {
		msg := config.TrustViolation(file(4242, 0o600), "/c/config.yaml", false, 1000)
		Expect(msg).To(ContainSubstring("owned by uid 4242"))
		Expect(msg).To(ContainSubstring("chown 1000 /c/config.yaml"))
	})

	It("applies to directories, honoring sticky only there", func() {
		dirMode := fs.ModeDir | 0o777 | fs.ModeSticky
		Expect(config.TrustViolation(file(1000, dirMode), "/d", true, 1000)).To(BeEmpty())
		Expect(config.TrustViolation(file(4242, dirMode), "/d", true, 1000)).To(ContainSubstring("directory /d is owned by uid 4242"))
		Expect(config.TrustViolation(file(1000, 0o666|fs.ModeSticky), "/f", false, 1000)).To(ContainSubstring("chmod go-w /f"))
	})
})

var _ = Describe("Validate relative program paths", func() {
	DescribeTable("rejects",
		func(p config.Profile, what string) {
			err := p.Validate("prod")
			Expect(err).To(MatchError(ContainSubstring(`profile "prod"`)))
			Expect(err).To(MatchError(ContainSubstring(what)))
			Expect(err).To(MatchError(ContainSubstring("relative path")))
		},
		Entry("./helper", config.Profile{PasswordCommand: []string{"./helper"}}, "password_command"),
		Entry("bin/helper", config.Profile{PasswordCommand: []string{"bin/helper", "x"}}, "password_command"),
		Entry("../helper", config.Profile{PasswordCommand: []string{"../helper"}}, "password_command"),
		Entry("tunnel ./proxy", config.Profile{Connect: &config.ConnectConfig{Via: "exec", Command: []string{"./proxy"}}}, "connect.command"),
	)

	DescribeTable("accepts",
		func(p config.Profile) { Expect(p.Validate("ok")).To(Succeed()) },
		Entry("bare name", config.Profile{PasswordCommand: []string{"aws", "rds"}}),
		Entry("absolute path", config.Profile{PasswordCommand: []string{"/usr/local/bin/helper"}}),
		Entry("relative path as an argument", config.Profile{PasswordCommand: []string{"sh", "./x"}}),
		Entry("tunnel bare name", config.Profile{Connect: &config.ConnectConfig{Via: "exec", Command: []string{"ssh", "-N"}}}),
		Entry("tunnel absolute", config.Profile{Connect: &config.ConnectConfig{Via: "exec", Command: []string{"/usr/bin/ssh"}}}),
	)
})
