package tui

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("refresh interval", func() {
	stop := func(a *App) {
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	}

	It("defaults to 2s everywhere", func() {
		a := NewApp(nil, nil, "test", "", "tester", false, nil)
		stop(a)
		Expect(a.refresher.Interval()).To(Equal(2 * time.Second))
		Expect(a.poller.Interval()).To(Equal(2 * time.Second))
		a.updateHeader()
		Expect(a.header.GetText(true)).To(ContainSubstring("Refresh: 2s"))
	})

	It("drives the poller, the refresher and the header", func() {
		a := NewApp(nil, nil, "test", "", "tester", false, nil, WithRefreshInterval(time.Second))
		stop(a)
		Expect(a.refresher.Interval()).To(Equal(time.Second))
		Expect(a.poller.Interval()).To(Equal(time.Second))
		a.updateHeader()
		Expect(a.header.GetText(true)).To(ContainSubstring("Refresh: 1s"))
	})

	It("ignores a non-positive interval", func() {
		a := NewApp(nil, nil, "test", "", "tester", false, nil, WithRefreshInterval(0))
		stop(a)
		Expect(a.refresher.Interval()).To(Equal(2 * time.Second))
	})
})
