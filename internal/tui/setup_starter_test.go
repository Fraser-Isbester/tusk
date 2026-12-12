package tui

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("Setup's starter rules", func() {
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv(config.EnvConfig, "")
		Expect(os.MkdirAll(filepath.Join(home, ".config", "tusk"), 0o750)).To(Succeed())
	})

	saved := func(name string) config.Profile {
		GinkgoHelper()
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p, err := cfg.ResolveProfile(name)
		Expect(err).NotTo(HaveOccurred())
		return p
	}

	It("adds the dry-run starter pack to a saved profile that has no rules, on disk and in the returned profile", func() {
		starter, err := rules.StarterRules()
		Expect(err).NotTo(HaveOccurred())
		p := config.Profile{Host: "db.example.com"}
		Expect(config.SaveProfile("new", p)).To(Succeed())

		got, err := addStarterRules("new", p)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Rules).To(Equal(starter))
		Expect(saved("new").Rules).To(Equal(starter))
		for _, r := range got.Rules {
			Expect(r.DryRun).To(BeTrue(), r.Name)
		}
	})

	It("leaves a profile that already has rules as it is", func() {
		own := []rules.RuleConfig{{Name: "mine", Resource: "query", When: "true", Action: "log"}}
		p := config.Profile{Host: "db.example.com", Rules: own}
		Expect(config.SaveProfile("old", p)).To(Succeed())
		Expect(config.SaveProfileRules("old", own)).To(Succeed())

		got, err := addStarterRules("old", p)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Rules).To(Equal(own))
		Expect(saved("old").Rules).To(HaveLen(1))
	})
})
