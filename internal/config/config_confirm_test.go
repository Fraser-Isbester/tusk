package config_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("confirm_kills", func() {
	var cfgPath string

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o750)).To(Succeed())
	})

	write := func(body string) {
		Expect(os.WriteFile(cfgPath, []byte(body), 0o600)).To(Succeed())
	}

	It("defaults to asking, for a profile without the key and for an empty Profile", func() {
		write("profiles:\n  dev:\n    host: localhost\n")
		Expect(mustProfile("dev").ConfirmKillsEnabled()).To(BeTrue())
		Expect(config.Profile{}.ConfirmKillsEnabled()).To(BeTrue())
	})

	It("asks when it is true", func() {
		write("profiles:\n  dev:\n    confirm_kills: true\n")
		Expect(mustProfile("dev").ConfirmKillsEnabled()).To(BeTrue())
	})

	It("skips the dialog only when a profile says false", func() {
		write("profiles:\n  fast:\n    confirm_kills: false\n  slow:\n    host: x\n")
		Expect(mustProfile("fast").ConfirmKillsEnabled()).To(BeFalse())
		Expect(mustProfile("slow").ConfirmKillsEnabled()).To(BeTrue())
	})

	It("rejects a value that is not a boolean, at load", func() {
		write("profiles:\n  dev:\n    confirm_kills: maybe\n")
		_, err := config.Load()
		Expect(err).To(HaveOccurred())

		write("profiles:\n  dev:\n    confirm_kills: [no]\n")
		_, err = config.Load()
		Expect(err).To(HaveOccurred())
	})

	It("is kept when the setup screen saves connection details", func() {
		write("profiles:\n  dev:\n    host: a\n    confirm_kills: false\n")
		Expect(config.SaveProfile("dev", config.Profile{Host: "b"})).To(Succeed())
		p := mustProfile("dev")
		Expect(p.Host).To(Equal("b"))
		Expect(p.ConfirmKillsEnabled()).To(BeFalse())
	})
})
