package tui

import (
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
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
