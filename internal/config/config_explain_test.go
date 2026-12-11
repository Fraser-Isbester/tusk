package config_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("explain", func() {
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

	It("is read at the top level and per profile, with off unquoted", func() {
		cfg, err := load("explain: off\nprofiles:\n  a: {host: x}\n  b: {host: y, explain: on}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Explain).To(Equal("off"))
		Expect(cfg.Profiles["b"].Explain).To(Equal("on"))
	})

	It("rejects an unknown top-level value", func() {
		_, err := load("explain: maybe\nprofiles:\n  a: {host: x}\n")
		Expect(err).To(MatchError(And(ContainSubstring(`"maybe"`), ContainSubstring("on or off"))))
	})

	It("rejects an unknown profile value when that profile is resolved, and names it", func() {
		cfg, err := load("profiles:\n  good: {host: x}\n  odd: {host: y, explain: analyze}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.ResolveProfile("good")).Error().NotTo(HaveOccurred())
		_, err = cfg.ResolveProfile("odd")
		Expect(err).To(MatchError(And(ContainSubstring(`profile "odd"`), ContainSubstring(`"analyze"`))))
	})

	It("keeps a profile's value when the profile is saved", func() {
		Expect(config.SaveProfile("p", config.Profile{Host: "h", Explain: "off"})).To(Succeed())
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Profiles["p"].Explain).To(Equal("off"))
	})

	DescribeTable("ResolveExplain: the profile wins over the top level, which wins over on",
		func(top, profile string, want bool) {
			got, err := config.ResolveExplain(&config.Config{Explain: top}, profile)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("nothing set", "", "", true),
		Entry("top level off", "off", "", false),
		Entry("profile off", "", "off", false),
		Entry("profile on overrides top level off", "off", "on", true),
		Entry("profile off overrides top level on", "on", "off", false),
		Entry("blank profile value inherits", "off", "  ", false),
		Entry("case and space are ignored", "", " OFF ", false),
	)

	It("works without a config (a direct connection string)", func() {
		got, err := config.ResolveExplain(nil, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeTrue())
	})

	It("rejects a bad value", func() {
		_, err := config.ResolveExplain(&config.Config{}, "bogus")
		Expect(err).To(HaveOccurred())
	})
})
