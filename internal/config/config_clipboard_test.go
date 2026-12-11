package config_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/clipboard"
	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("clipboard", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
	})

	load := func(body string) (*config.Config, error) {
		GinkgoHelper()
		dir := filepath.Join(home, ".config", "tusk")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600)).To(Succeed())
		return config.Load()
	}

	It("is read at the top level and per profile", func() {
		cfg, err := load("clipboard: osc52\nprofiles:\n  a: {host: x}\n  b: {host: y, clipboard: native}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Clipboard).To(Equal("osc52"))
		Expect(cfg.Profiles["b"].Clipboard).To(Equal("native"))
	})

	It("rejects an unknown top-level value", func() {
		_, err := load("clipboard: xclip\nprofiles:\n  a: {host: x}\n")
		Expect(err).To(MatchError(And(ContainSubstring(`"xclip"`), ContainSubstring("auto, osc52, native or off"))))
	})

	It("rejects an unknown profile value when that profile is resolved, and names it", func() {
		cfg, err := load("profiles:\n  good: {host: x}\n  odd: {host: y, clipboard: pbcopy}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.ResolveProfile("good")).Error().NotTo(HaveOccurred())
		_, err = cfg.ResolveProfile("odd")
		Expect(err).To(MatchError(And(ContainSubstring(`profile "odd"`), ContainSubstring(`"pbcopy"`))))
	})

	It("keeps a profile's value when the profile is saved", func() {
		Expect(config.SaveProfile("p", config.Profile{Host: "h", Clipboard: "off"})).To(Succeed())
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Profiles["p"].Clipboard).To(Equal("off"))
	})

	Describe("ResolveClipboard", func() {
		DescribeTable("the profile wins over the top level, which wins over auto",
			func(top, profile string, want clipboard.Mode) {
				got, err := config.ResolveClipboard(&config.Config{Clipboard: top}, profile)
				Expect(err).NotTo(HaveOccurred())
				Expect(got).To(Equal(want))
			},
			Entry("nothing set", "", "", clipboard.Auto),
			Entry("top level only", "osc52", "", clipboard.OSC52),
			Entry("profile only", "", "native", clipboard.Native),
			Entry("profile overrides", "osc52", "off", clipboard.Off),
			Entry("blank profile value inherits", "native", "  ", clipboard.Native),
		)

		It("works without a config (a direct connection string)", func() {
			got, err := config.ResolveClipboard(nil, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(clipboard.Auto))
		})

		It("rejects a bad value", func() {
			_, err := config.ResolveClipboard(&config.Config{}, "bogus")
			Expect(err).To(HaveOccurred())
		})
	})
})
