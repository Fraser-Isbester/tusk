package main

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/session"
)

var _ = Describe("establish", func() {
	cfg := &config.Config{Profiles: map[string]config.Profile{
		"fast": {Host: "x", RefreshInterval: time.Millisecond},
	}}

	It("fails on a profile whose settings are bad rather than opening setup, which cannot fix them", func() {
		sess, reason, err := establish(session.Opener{}, cfg, "fast", nil)
		Expect(sess).To(BeNil())
		Expect(reason).To(BeEmpty())
		Expect(err).To(MatchError(And(ContainSubstring(`profile "fast"`), ContainSubstring("below the 500ms minimum"))))
	})

	It("still sends a missing profile to setup", func() {
		sess, reason, err := establish(session.Opener{}, cfg, "absent", nil)
		Expect(sess).To(BeNil())
		Expect(err).NotTo(HaveOccurred())
		Expect(reason).To(ContainSubstring(`profile "absent" not found`))
	})
})
