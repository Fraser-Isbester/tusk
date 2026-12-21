package theme_test

import (
	"os"
	"path/filepath"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

var _ = Describe("Skins", func() {
	AfterEach(func() {
		def, err := theme.LoadSkin("default")
		Expect(err).NotTo(HaveOccurred())
		theme.ApplySkin(def)
	})

	It("exposes all required built-in skins and validates each", func() {
		names := theme.BuiltinSkinNames()
		Expect(names).To(ContainElements(
			"default",
			"dracula",
			"nord",
			"solarized-dark",
			"monokai",
			"high-contrast",
		))

		for _, name := range names {
			s, err := theme.LoadSkin(name)
			Expect(err).NotTo(HaveOccurred(), "built-in skin %s", name)
			Expect(s.Name).To(Equal(name))
			Expect(theme.ValidateSkin(s)).To(Succeed(), "validate built-in skin %s", name)
		}
	})

	It("returns the default skin for an empty name", func() {
		s, err := theme.LoadSkin("")
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Name).To(Equal("default"))
	})

	It("loads a YAML skin from searchDirs (.yaml and .yml)", func() {
		dir := GinkgoT().TempDir()
		yamlPath := filepath.Join(dir, "custom.yaml")
		Expect(os.WriteFile(yamlPath, []byte(`
logo: "#112233"
border: "#445566"
warning: "yellow"
`), 0o600)).To(Succeed())

		s, err := theme.LoadSkin("custom", dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Name).To(Equal("custom"))
		Expect(s.Logo).To(Equal("#112233"))
		Expect(s.Border).To(Equal("#445566"))
		Expect(s.Warning).To(Equal("yellow"))

		ymlPath := filepath.Join(dir, "alt.yml")
		Expect(os.WriteFile(ymlPath, []byte(`
name: alternate
error: "#ff0000"
`), 0o600)).To(Succeed())

		s2, err := theme.LoadSkin("alt", dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(s2.Name).To(Equal("alternate"))
		Expect(s2.Error).To(Equal("#ff0000"))
	})

	It("loads a YAML skin from a direct file path", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "direct.yaml")
		Expect(os.WriteFile(path, []byte("accent: \"#abcdef\"\n"), 0o600)).To(Succeed())

		s, err := theme.LoadSkin(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Name).To(Equal("direct"))
		Expect(s.Accent).To(Equal("#abcdef"))
	})

	It("rejects invalid colors in a YAML skin file", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "bad.yaml")
		Expect(os.WriteFile(path, []byte("border: not-a-color\n"), 0o600)).To(Succeed())

		_, err := theme.LoadSkin("bad", dir)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("border"))
	})

	It("returns an error when a skin is not found", func() {
		_, err := theme.LoadSkin("nonexistent-skin", GinkgoT().TempDir())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not found"))
	})

	It("applies skin colors and falls back to default for omitted fields", func() {
		dracula, err := theme.LoadSkin("dracula")
		Expect(err).NotTo(HaveOccurred())
		theme.ApplySkin(dracula)

		Expect(theme.Hex(theme.ColorLogo)).To(Equal("#bd93f9"))
		Expect(theme.Hex(theme.ColorRed)).To(Equal("#ff5555"))
		Expect(theme.Hex(theme.ColorSelectedBg)).To(Equal("#44475a"))
		Expect(theme.CurrentSkin().Name).To(Equal("dracula"))

		fg, bg, attrs := theme.SelectedStyle.Decompose()
		Expect(theme.Hex(fg)).To(Equal("#f8f8f2"))
		Expect(theme.Hex(bg)).To(Equal("#44475a"))
		Expect(attrs & tcell.AttrBold).NotTo(BeZero())

		// Partial skin inherits defaults for unspecified fields.
		theme.ApplySkin(theme.Skin{Name: "partial", Error: "#123456"})
		Expect(theme.Hex(theme.ColorRed)).To(Equal("#123456"))
		Expect(theme.Hex(theme.ColorLogo)).To(Equal("#00d7ff"))
	})
})
