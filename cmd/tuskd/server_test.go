package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ops handler", func() {
	var (
		clock *fakeClock
		tel   *telemetry
		h     http.Handler
	)
	BeforeEach(func() {
		clock = newFakeClock()
		tel = newTelemetry(clock.Now, 2*time.Second)
		h = opsHandler(tel.reg.Handler(), tel.health.Ready)
	})

	get := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}

	It("serves /metrics in text format", func() {
		rec := get(http.MethodGet, "/metrics")
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Header().Get("Content-Type")).To(Equal("text/plain; version=0.0.4; charset=utf-8"))
		Expect(rec.Body.String()).To(ContainSubstring("# TYPE tuskd_evaluations_total counter"))
	})

	It("reports liveness regardless of readiness", func() {
		rec := get(http.MethodGet, "/healthz")
		Expect(rec.Code).To(Equal(http.StatusOK))
	})

	It("flips /readyz between 503 and 200 as fetches fail and recover", func() {
		rec := get(http.MethodGet, "/readyz")
		Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
		Expect(rec.Body.String()).To(Equal("not ready: no evaluation has completed yet\n"))

		tel.ObserveTick(tickResult{})
		Expect(get(http.MethodGet, "/readyz").Code).To(Equal(http.StatusOK))

		clock.Advance(time.Second)
		tel.ObserveTick(tickResult{TransactionsErr: errors.New("conn refused")})
		rec = get(http.MethodGet, "/readyz")
		Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
		Expect(rec.Body.String()).To(Equal("not ready: last evaluation failed to fetch: transactions\n"))
		Expect(get(http.MethodGet, "/healthz").Code).To(Equal(http.StatusOK))

		clock.Advance(time.Second)
		tel.ObserveTick(tickResult{})
		Expect(get(http.MethodGet, "/readyz").Code).To(Equal(http.StatusOK))
	})

	It("rejects other methods and unknown paths", func() {
		Expect(get(http.MethodPost, "/metrics").Code).To(Equal(http.StatusMethodNotAllowed))
		Expect(get(http.MethodGet, "/nope").Code).To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("ops server", func() {
	It("fails startup when the address is already bound", func() {
		ln, err := listenOps("127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = ln.Close() }()

		_, err = listenOps(ln.Addr().String())
		Expect(err).To(MatchError(ContainSubstring("listening on")))
	})

	It("fails startup on an invalid address", func() {
		_, err := listenOps("not-an-address")
		Expect(err).To(HaveOccurred())
	})

	It("serves over a real socket and shuts down gracefully when the context is canceled", func() {
		ln, err := listenOps("127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		tel := newTelemetry(time.Now, time.Second)
		srv := newOpsServer(opsHandler(tel.reg.Handler(), tel.health.Ready))

		Expect(srv.ReadHeaderTimeout).To(BeNumerically(">", 0))
		Expect(srv.IdleTimeout).To(BeNumerically(">", 0))

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- serveOps(ctx, srv, ln, time.Second) }()

		url := "http://" + ln.Addr().String() + "/healthz"
		Eventually(func() (int, error) {
			resp, err := http.Get(url) //nolint:gosec // loopback test server
			if err != nil {
				return 0, err
			}
			defer func() { _ = resp.Body.Close() }()
			return resp.StatusCode, nil
		}).Should(Equal(http.StatusOK))

		cancel()
		Eventually(done).Should(Receive(BeNil()))

		_, err = net.DialTimeout("tcp", ln.Addr().String(), 200*time.Millisecond)
		Expect(err).To(HaveOccurred())
	})
})
