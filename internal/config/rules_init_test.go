package config_test

import (
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("AddProfileRulesYAML", func() {
	const pack = "rules:\n  # why this rule\n  - name: r1\n    resource: query\n    when: \"true\"\n    action: log\n    dry_run: true\n"

	var cfgPath string

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
	})

	read := func() string {
		b, err := os.ReadFile(cfgPath) //nolint:gosec // test-controlled temp path
		Expect(err).NotTo(HaveOccurred())
		return string(b)
	}

	It("creates the config and profile when missing, keeping pack comments", func() {
		Expect(config.AddProfileRulesYAML("dev", []byte(pack))).To(Succeed())
		Expect(read()).To(ContainSubstring("# why this rule"))
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Profiles["dev"].Rules).To(HaveLen(1))
	})

	It("returns ErrProfileHasRules and leaves the file byte-identical", func() {
		Expect(config.AddProfileRulesYAML("dev", []byte(pack))).To(Succeed())
		before := read()
		err := config.AddProfileRulesYAML("dev", []byte(pack))
		Expect(errors.Is(err, config.ErrProfileHasRules)).To(BeTrue())
		Expect(read()).To(Equal(before))
	})

	It("rejects a pack without a rules sequence", func() {
		Expect(config.AddProfileRulesYAML("dev", []byte("foo: bar\n"))).To(MatchError(ContainSubstring("no top-level rules")))
		_, err := os.Stat(cfgPath)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})
})
