package config_test

import (
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("SaveProfile credentials", func() {
	var cfgPath string

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		isolateLibpqEnv(home)
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
	})

	read := func() string {
		data, err := os.ReadFile(cfgPath) //nolint:gosec // test-controlled temp path
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	// What the setup screen produces when the password field is left blank.
	It("writes no password key for a blank password, so pgpass applies", func() {
		Expect(config.SaveProfile("tun", config.Profile{
			User: "monitor", Password: "", Database: "app", SSLMode: "disable",
			Connect: &config.ConnectConfig{Via: "kube-port-forward", Target: "svc/pg", RemotePort: 5432},
		})).To(Succeed())
		out := read()
		Expect(out).NotTo(ContainSubstring("password"))
		Expect(out).To(ContainSubstring("user: monitor"))
	})

	It("round-trips the credential-source fields", func() {
		Expect(config.SaveProfile("rds", config.Profile{
			Host: "db.internal", User: "iam", Service: "svc",
			PasswordCommand: []string{"aws", "rds", "generate-db-auth-token"}, PasswordCommandTimeout: 15 * time.Second,
		})).To(Succeed())
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p := cfg.Profiles["rds"]
		Expect(p.PasswordCommand).To(Equal([]string{"aws", "rds", "generate-db-auth-token"}))
		Expect(p.PasswordCommandTimeout).To(Equal(15 * time.Second))
		Expect(p.Service).To(Equal("svc"))
	})
})
