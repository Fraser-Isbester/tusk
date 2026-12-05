package tui

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("profile color", func() {
	newApp := func(color string) *App {
		a := NewApp(testSession("prod", color, "tester", false), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		a.updateHeader()
		return a
	}

	It("renders the profile name as a chip in the profile color", func() {
		a := newApp("#cc0000")
		Expect(a.header.GetText(false)).To(ContainSubstring("[#ffffff:#cc0000:b] prod [-:-:-]"))
		Expect(a.header.GetText(true)).To(ContainSubstring("Profile:  prod "))
	})

	It("accepts color names", func() {
		a := newApp("yellow")
		Expect(a.header.GetText(false)).To(MatchRegexp(`\[#000000:#[0-9a-f]{6}:b\] prod `))
	})

	It("uses the color for the status pill with a readable foreground", func() {
		a := newApp("#cc0000")
		Expect(a.status.GetText(false)).To(ContainSubstring("[#ffffff:#cc0000:b] queries [-:-:-]"))
	})

	It("keeps the default look without a color", func() {
		a := newApp("")
		Expect(a.header.GetText(false)).To(ContainSubstring("[white]prod[-]"))
		Expect(a.status.GetText(false)).To(ContainSubstring("[#000000:#00D7FF:b] queries [-:-:-]"))
		Expect(a.takeColorWarning()).To(BeEmpty())
	})

	It("falls back to the default look for an invalid color and reports it once", func() {
		a := newApp("not-a-color")
		Expect(a.header.GetText(false)).To(ContainSubstring("[white]prod[-]"))
		Expect(a.status.GetText(false)).To(ContainSubstring("[#000000:#00D7FF:b] queries [-:-:-]"))

		warning := a.takeColorWarning()
		Expect(warning).To(ContainSubstring(`"prod"`))
		Expect(warning).To(ContainSubstring(`"not-a-color"`))
		Expect(a.takeColorWarning()).To(BeEmpty(), "reported once")
	})
})
