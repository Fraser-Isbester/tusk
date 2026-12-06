//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type countingReloader struct{ n atomic.Int32 }

func (c *countingReloader) Reload() error { c.n.Add(1); return nil }

var _ = Describe("reloadLoop", func() {
	It("reloads when the process receives a real SIGHUP", func() {
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP) // before sending, so the default action never kills the test
		DeferCleanup(func() { signal.Stop(hup) })

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		cr := &countingReloader{}
		go func() { defer close(done); reloadLoop(ctx, hup, cr) }()

		Expect(syscall.Kill(os.Getpid(), syscall.SIGHUP)).To(Succeed())
		Eventually(cr.n.Load, 2*time.Second).Should(BeEquivalentTo(1))

		cancel()
		Eventually(done, 2*time.Second).Should(BeClosed())
	})
})
