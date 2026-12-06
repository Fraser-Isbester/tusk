package theme_test

import (
	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

var _ = Describe("ParseColor", func() {
	DescribeTable("accepts",
		func(in string, want tcell.Color) {
			got, err := theme.ParseColor(in)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("a name", "red", tcell.ColorRed),
		Entry("a name, any case", "  DarkOrange ", tcell.ColorDarkOrange),
		Entry("#RRGGBB", "#FF8800", tcell.NewRGBColor(0xFF, 0x88, 0x00)),
		Entry("#rrggbb lowercase", "#ff8800", tcell.NewRGBColor(0xFF, 0x88, 0x00)),
		Entry("empty as no color", "", tcell.ColorDefault),
		Entry("blank as no color", "   ", tcell.ColorDefault),
	)

	DescribeTable("rejects, falling back to the default",
		func(in string) {
			got, err := theme.ParseColor(in)
			Expect(err).To(MatchError(ContainSubstring(in)))
			Expect(got).To(Equal(tcell.ColorDefault))
		},
		Entry("an unknown name", "puce-ish"),
		Entry("short hex", "#fff"),
		Entry("hex without #", "ff8800"),
		Entry("non-hex digits", "#gg8800"),
		Entry("signed hex", "#-12345"),
		Entry("too long", "#ff88001"),
	)
})

var _ = Describe("color tags", func() {
	It("formats a tview tag value", func() {
		Expect(theme.Hex(tcell.NewRGBColor(0xFF, 0x00, 0x10))).To(Equal("#ff0010"))
		Expect(theme.Hex(tcell.ColorRed)).To(MatchRegexp(`^#[0-9a-f]{6}$`))
	})

	It("picks a readable foreground", func() {
		Expect(theme.ContrastFg(tcell.ColorYellow)).To(Equal("#000000"))
		Expect(theme.ContrastFg(tcell.ColorNavy)).To(Equal("#ffffff"))
		Expect(theme.ContrastFg(tcell.NewRGBColor(0xFF, 0x5F, 0x5F))).To(Equal("#000000"))
	})
})
