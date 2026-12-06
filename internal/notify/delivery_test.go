package notify_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("HTTP delivery", func() {
	var (
		clk *fakeClock
		rec *recorder
		d   *notify.Dispatcher
	)

	start := func(url string, mut func(*notify.Config), vars map[string]string) {
		c := notify.Config{Type: "webhook", URL: url, Dedupe: ptr(time.Duration(0))}
		if mut != nil {
			mut(&c)
		}
		d.Apply(mustPlan(map[string]notify.Config{"n": c}, routeTo("r", "n"), env(vars)))
	}
	emit := func() { d.ViolationEvent(violation("r", 1, false), event(rules.EventSent)) }

	BeforeEach(func() {
		clk, rec = newFakeClock(), newRecorder()
		d = newDispatcher(clk, rec, 0)
		DeferCleanup(stop(d, clk))
	})

	It("delivers a message with the configured headers", func() {
		rcv := newReceiver(200)
		start(rcv.URL+"/hook", func(c *notify.Config) { c.Headers = map[string]string{"X-Token": "${T}"} }, map[string]string{"T": "t1"})
		emit()
		Eventually(func() int { return rec.Get("n", "delivered") }).Should(Equal(1))
		Expect(rcv.Requests()[0].Header.Get("X-Token")).To(Equal("t1"))
		Expect(rcv.Requests()[0].Path).To(Equal("/hook"))
	})

	It("retries a 500 with exponential backoff on the injected clock", func() {
		rcv := newReceiver(500, 500, 200)
		start(rcv.URL, nil, nil)
		emit()

		Eventually(rcv.Count).Should(Equal(1))
		Eventually(clk.Waiting).Should(Equal(1))
		clk.Advance(499 * time.Millisecond)
		Expect(clk.Waiting()).To(Equal(1), "the backoff timer has not fired")
		Expect(rcv.Count()).To(Equal(1))
		clk.Advance(time.Millisecond)

		Eventually(rcv.Count).Should(Equal(2))
		Eventually(clk.Waiting).Should(Equal(1))
		clk.Advance(999 * time.Millisecond)
		Expect(clk.Waiting()).To(Equal(1), "the backoff timer has not fired")
		Expect(rcv.Count()).To(Equal(2))
		clk.Advance(time.Millisecond)

		Eventually(rcv.Count).Should(Equal(3))
		Eventually(func() int { return rec.Get("n", "delivered") }).Should(Equal(1))
		Expect(rec.Get("n", "failed")).To(BeZero())
	})

	It("gives up after three attempts", func() {
		rcv := newReceiver(503)
		start(rcv.URL, nil, nil)
		emit()
		Eventually(func() int {
			clk.Advance(time.Minute)
			return rec.Get("n", "failed")
		}).Should(Equal(1))
		Expect(rcv.Count()).To(Equal(3))
		Expect(rec.Get("n", "delivered")).To(BeZero())
	})

	It("waits for Retry-After on a 429, up to a cap", func() {
		rcv := newReceiver(429, 200)
		rcv.headers = map[string]string{"Retry-After": "7"}
		start(rcv.URL, nil, nil)
		emit()
		Eventually(rcv.Count).Should(Equal(1))
		Eventually(clk.Waiting).Should(Equal(1))
		clk.Advance(6999 * time.Millisecond)
		Expect(clk.Waiting()).To(Equal(1), "the backoff timer has not fired")
		Expect(rcv.Count()).To(Equal(1))
		clk.Advance(time.Millisecond)
		Eventually(rcv.Count).Should(Equal(2))
	})

	It("caps an excessive Retry-After", func() {
		rcv := newReceiver(429, 200)
		rcv.headers = map[string]string{"Retry-After": "3600"}
		start(rcv.URL, nil, nil)
		emit()
		Eventually(clk.Waiting).Should(Equal(1))
		clk.Advance(29*time.Second + 999*time.Millisecond)
		Expect(clk.Waiting()).To(Equal(1), "the backoff timer has not fired")
		Expect(rcv.Count()).To(Equal(1))
		clk.Advance(time.Millisecond)
		Eventually(rcv.Count).Should(Equal(2))
	})

	It("does not retry other 4xx", func() {
		rcv := newReceiver(400)
		start(rcv.URL, nil, nil)
		emit()
		Eventually(func() int { return rec.Get("n", "failed") }).Should(Equal(1))
		Expect(rcv.Count()).To(Equal(1))
		Expect(clk.Waiting()).To(BeZero())
	})

	It("retries network errors", func() {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				conn, _, err := w.(http.Hijacker).Hijack()
				Expect(err).NotTo(HaveOccurred())
				_ = conn.Close()
				return
			}
			w.WriteHeader(200)
		}))
		DeferCleanup(srv.Close)
		start(srv.URL, nil, nil)
		emit()
		Eventually(clk.Waiting).Should(Equal(1))
		clk.Advance(time.Second)
		Eventually(func() int { return rec.Get("n", "delivered") }).Should(Equal(1))
		Expect(hits.Load()).To(Equal(int32(2)))
	})

	It("does not follow a redirect to another host", func() {
		var elsewhere atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
		DeferCleanup(other.Close)
		var origin atomic.Int32
		src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin.Add(1)
			http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
		}))
		DeferCleanup(src.Close)

		start(src.URL, func(c *notify.Config) { c.Headers = map[string]string{"Authorization": "Bearer x"} }, nil)
		emit()
		Eventually(func() int { return rec.Get("n", "failed") }).Should(Equal(1))
		Expect(origin.Load()).To(Equal(int32(1)), "a redirect is not retried")
		Expect(elsewhere.Load()).To(BeZero())
	})

	It("honors the configured timeout", func() {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		DeferCleanup(srv.Close)
		DeferCleanup(func() { close(release) })
		start(srv.URL, func(c *notify.Config) { c.Timeout = 50 * time.Millisecond }, nil)
		emit()
		Eventually(clk.Waiting, 2*time.Second).Should(Equal(1), "timed out attempt is retried")
	})
})

var _ = Describe("secret handling", func() {
	const urlSecret = "SECRET-TOKEN-in-path"
	const headerSecret = "hdr-secret-value"

	It("keeps the URL and header values out of delivery errors", func() {
		srv := httptest.NewServer(http.NotFoundHandler())
		base := srv.URL
		srv.Close() // connection refused: the error is a *url.Error quoting the URL
		p := mustPlan(map[string]notify.Config{"n": {
			Type: "webhook", URL: base + "/services/" + urlSecret,
			Headers: map[string]string{"Authorization": "Bearer ${T}"},
		}}, nil, env(map[string]string{"T": headerSecret}))

		err := p.Specs[0].Notifier.Notify(context.Background(), notify.Message{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(urlSecret))
		Expect(err.Error()).NotTo(ContainSubstring(headerSecret))
		Expect(err.Error()).NotTo(ContainSubstring("/services/"))
		Expect(err.Error()).NotTo(ContainSubstring(`Post "`))
	})

	It("keeps them out of the operational log across retries and final failure", func() {
		logs := captureLogs()
		srv := httptest.NewServer(http.NotFoundHandler())
		base := srv.URL
		srv.Close()

		clk, rec := newFakeClock(), newRecorder()
		d := newDispatcher(clk, rec, 0)
		DeferCleanup(stop(d, clk))
		d.Apply(mustPlan(map[string]notify.Config{"oncall": {
			Type: "slack", URL: base + "/services/" + urlSecret,
			Headers: map[string]string{"Authorization": "Bearer ${T}"},
		}}, routeTo("r", "oncall"), env(map[string]string{"T": headerSecret})))
		d.ViolationEvent(violation("r", 1, false), event(rules.EventSent))

		Eventually(func() int {
			clk.Advance(time.Minute)
			return rec.Get("oncall", "failed")
		}).Should(Equal(1))

		out := logs.String()
		Expect(out).To(ContainSubstring("notification failed"))
		Expect(out).To(ContainSubstring("notifier=oncall"))
		Expect(out).NotTo(ContainSubstring(urlSecret))
		Expect(out).NotTo(ContainSubstring(headerSecret))
		Expect(out).NotTo(ContainSubstring("/services/"))
	})

	It("interprets an HTTP-date Retry-After against the injected clock", func() {
		clk := newFakeClock()
		rcv := newReceiver(429)
		rcv.headers = map[string]string{"Retry-After": clk.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)}
		e := env(nil)
		e.Clock = clk
		p := mustPlan(map[string]notify.Config{"n": {Type: "webhook", URL: rcv.URL}}, nil, e)

		err := p.Specs[0].Notifier.Notify(context.Background(), notify.Message{})
		var de *notify.DeliveryError
		Expect(errors.As(err, &de)).To(BeTrue())
		Expect(de.Retryable).To(BeTrue())
		Expect(de.RetryAfter).To(Equal(10 * time.Second))
	})

	It("does not put the redirect target or response body in errors", func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://elsewhere.example/"+urlSecret)
			w.WriteHeader(http.StatusFound)
			_, _ = w.Write([]byte(urlSecret))
		}))
		DeferCleanup(srv.Close)
		p := mustPlan(map[string]notify.Config{"n": {Type: "webhook", URL: srv.URL}}, nil, env(nil))
		err := p.Specs[0].Notifier.Notify(context.Background(), notify.Message{})
		Expect(err).To(MatchError(ContainSubstring("redirects are not followed")))
		Expect(err.Error()).NotTo(ContainSubstring(urlSecret))
	})
})

func ptr[T any](v T) *T { return &v }
