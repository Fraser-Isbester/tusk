package view

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ = Describe("capabilityNoticeText", func() {
	It("names each limitation and points to tusk doctor", func() {
		c := client.Capabilities{User: "tusk", StatStatements: client.StatStatementsOK}
		text := capabilityNoticeText(c.Problems())
		Expect(text).To(ContainSubstring("blank for other users' sessions"))
		Expect(text).To(ContainSubstring("Cancel/terminate fails"))
		Expect(text).To(ContainSubstring("tusk doctor"))
	})
})
