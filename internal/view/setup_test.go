package view

import (
	"time"

	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("addCredFields", func() {
	It("labels the tunnel password field plainly, with no pgpass hint", func() {
		form := tview.NewForm()
		user, pass, dbname, sslmode := "", "", "", "disable"
		addCredFields(form, &user, &pass, &dbname, &sslmode)

		Expect(form.GetFormItemByLabel("DB password")).NotTo(BeNil())
		for i := 0; i < form.GetFormItemCount(); i++ {
			Expect(form.GetFormItem(i).GetLabel()).NotTo(ContainSubstring("pgpass"))
		}
	})
})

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
