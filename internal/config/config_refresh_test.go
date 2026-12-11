package config_test

import (
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

var _ = Describe("refresh_interval", func() {
	Describe("Load", func() {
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

		It("reads a duration string", func() {
			cfg, err := load("profiles:\n  p: {host: x, refresh_interval: 1s}\n")
			Expect(err).NotTo(HaveOccurred())
			Expect(cfg.Profiles["p"].RefreshInterval).To(Equal(time.Second))
		})

		It("accepts exactly the minimum", func() {
			_, err := load("profiles:\n  p: {host: x, refresh_interval: 500ms}\n")
			Expect(err).NotTo(HaveOccurred())
		})

		It("treats unset and explicit 0 as the 2s default", func() {
			cfg, err := load("profiles:\n  a: {host: x}\n  b: {host: y, refresh_interval: 0s}\n")
			Expect(err).NotTo(HaveOccurred())
			Expect(cfg.Profiles["a"].RefreshInterval).To(Equal(2 * time.Second))
			Expect(cfg.Profiles["b"].RefreshInterval).To(Equal(2 * time.Second))
		})

		resolve := func(body, name string) error {
			GinkgoHelper()
			cfg, err := load(body)
			Expect(err).NotTo(HaveOccurred())
			_, err = cfg.ResolveProfile(name)
			return err
		}

		It("rejects an interval below 500ms when the profile is resolved, and names it", func() {
			err := resolve("profiles:\n  fast: {host: x, refresh_interval: 100ms}\n", "fast")
			Expect(err).To(MatchError(ContainSubstring(`profile "fast"`)))
			Expect(err).To(MatchError(ContainSubstring("below the 500ms minimum")))
		})

		It("rejects a negative interval when the profile is resolved", func() {
			err := resolve("profiles:\n  neg: {host: x, refresh_interval: -1s}\n", "neg")
			Expect(err).To(MatchError(ContainSubstring(`profile "neg"`)))
		})

		It("still loads, and resolves a good profile, when another profile is bad", func() {
			body := "profiles:\n  good: {host: x}\n  fast: {host: y, refresh_interval: 1ms}\n"
			Expect(resolve(body, "good")).To(Succeed())
			Expect(resolve(body, "fast")).To(MatchError(ContainSubstring(`profile "fast"`)))
		})
	})

	DescribeTable("ResolveRefreshInterval precedence",
		func(override, profile, want time.Duration) {
			got, err := config.ResolveRefreshInterval(override, profile)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("nothing set", time.Duration(0), time.Duration(0), 2*time.Second),
		Entry("profile only", time.Duration(0), 5*time.Second, 5*time.Second),
		Entry("flag only", time.Second, time.Duration(0), time.Second),
		Entry("flag beats profile", time.Second, 5*time.Second, time.Second),
		Entry("flag can be slower than the profile", 10*time.Second, time.Second, 10*time.Second),
	)

	It("rejects a flag below the minimum even when the profile is fine", func() {
		_, err := config.ResolveRefreshInterval(100*time.Millisecond, 5*time.Second)
		Expect(err).To(MatchError(ContainSubstring("--refresh")))
		Expect(err).To(MatchError(ContainSubstring("500ms")))
	})

	It("rejects a negative flag", func() {
		_, err := config.ResolveRefreshInterval(-time.Second, 0)
		Expect(err).To(HaveOccurred())
	})
})
