package version

import (
	"runtime/debug"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func buildInfo(mainVersion string, settings map[string]string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		info := &debug.BuildInfo{Main: debug.Module{Version: mainVersion}}
		for k, v := range settings {
			info.Settings = append(info.Settings, debug.BuildSetting{Key: k, Value: v})
		}
		return info, true
	}
}

var noBuildInfo = func() (*debug.BuildInfo, bool) { return nil, false }

var _ = Describe("render", func() {
	It("renders stamped values", func() {
		Expect(render("0.2.0", "abc1234def", "2026-01-02T03:04:05Z", noBuildInfo)).
			To(Equal("v0.2.0 (abc1234, 2026-01-02)"))
	})

	It("does not double the v prefix", func() {
		Expect(render("v0.2.0", "abc1234", "2026-01-02", noBuildInfo)).
			To(Equal("v0.2.0 (abc1234, 2026-01-02)"))
	})

	It("prefers stamped values over build info", func() {
		read := buildInfo("v9.9.9", map[string]string{"vcs.revision": "ffffffff"})
		Expect(render("0.2.0", "abc1234", "2026-01-02", read)).
			To(Equal("v0.2.0 (abc1234, 2026-01-02)"))
	})

	It("omits missing metadata", func() {
		Expect(render("0.2.0", "abc1234", "", noBuildInfo)).To(Equal("v0.2.0 (abc1234)"))
		Expect(render("0.2.0", "", "", noBuildInfo)).To(Equal("v0.2.0"))
	})

	It("falls back to the module version for go install", func() {
		Expect(render("dev", "", "", buildInfo("v0.3.1", nil))).To(Equal("v0.3.1"))
	})

	It("falls back to VCS settings for local builds", func() {
		read := buildInfo("(devel)", map[string]string{
			"vcs.revision": "0123456789abcdef",
			"vcs.time":     "2026-02-03T10:00:00Z",
		})
		Expect(render("dev", "", "", read)).To(Equal("dev (0123456, 2026-02-03)"))
	})

	It("reports dev when no build info is available", func() {
		Expect(render("dev", "", "", noBuildInfo)).To(Equal("dev"))
	})
})
