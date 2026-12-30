package view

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

	It("reports, rather than drops, a starter pack that could not be added", func() {
		// On disk the profile has rules the in-memory copy does not, as when
		// the file was edited after tusk read it: the pack is refused.
		own := []rules.RuleConfig{{Name: "mine", Resource: "query", When: "true", Action: "log"}}
		Expect(config.SaveProfile("edited", config.Profile{Host: "h"})).To(Succeed())
		Expect(config.SaveProfileRules("edited", own)).To(Succeed())

		cfg := &config.Config{}
		conn := config.Profile{Host: "h"}
		got, warning := saveFromSetup(cfg, "edited", conn, conn, true)
		Expect(warning).To(ContainSubstring("starter rules were not added"))
		Expect(got.Rules).To(BeEmpty())
		Expect(cfg.Profiles).To(HaveKey("edited"), "the profile itself was saved")
	})

	It("saves with the starter pack and no warning", func() {
		cfg := &config.Config{}
		conn := config.Profile{Host: "h"}
		got, warning := saveFromSetup(cfg, "fresh", conn, conn, true)
		Expect(warning).To(BeEmpty())
		Expect(got.Rules).NotTo(BeEmpty())
		Expect(cfg.DefaultProfile).To(Equal("fresh"))
	})
})

var _ = Describe("startup notice", func() {
	It("is shown once", func() {
		a := NewApp(testSession("prod", ""), nil, WithStartupNotice("connected, but the starter rules were not added"))
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		title, msg := a.takeStartupMessage()
		Expect(title).To(Equal("Setup"))
		Expect(msg).To(ContainSubstring("starter rules"))
		_, msg = a.takeStartupMessage()
		Expect(msg).To(BeEmpty())
	})

	It("shares one message box with an invalid profile color, so neither replaces the other", func() {
		a := NewApp(testSession("prod", "not-a-color"), nil, WithStartupNotice("the starter rules were not added"))
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		_, msg := a.takeStartupMessage()
		Expect(msg).To(And(ContainSubstring(`"not-a-color"`), ContainSubstring("starter rules were not added")))
		_, msg = a.takeStartupMessage()
		Expect(msg).To(BeEmpty())
	})
})
