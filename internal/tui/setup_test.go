package tui

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("withConnection", func() {
	It("replaces the connection fields and keeps everything else of the profile", func() {
		five := 5
		base := config.Profile{
			Host: "old", Port: 5432, User: "old", Password: "old", Database: "old", SSLMode: "require", URL: "postgres://old",
			Connect:             &config.ConnectConfig{Via: "exec"},
			Readonly:            true,
			Color:               "red",
			RefreshInterval:     3 * time.Second,
			Rules:               []rules.RuleConfig{{Name: "r"}},
			Protect:             &rules.ProtectConfig{Users: []string{"ops"}},
			MaxActionsPerTick:   &five,
			MaxActionsPerMinute: &five,
		}
		got := withConnection(base, config.Profile{URL: "postgres://new"})

		Expect(got.URL).To(Equal("postgres://new"))
		Expect(got.Host).To(BeEmpty())
		Expect(got.Connect).To(BeNil())
		Expect(got.Readonly).To(BeTrue())
		Expect(got.Color).To(Equal("red"))
		Expect(got.RefreshInterval).To(Equal(3 * time.Second))
		Expect(got.Rules).To(HaveLen(1))
		Expect(got.Protect.Users).To(Equal([]string{"ops"}))
		Expect(*got.MaxActionsPerTick).To(Equal(5))
		Expect(*got.MaxActionsPerMinute).To(Equal(5))
	})
})
