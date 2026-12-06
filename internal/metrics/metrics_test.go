package metrics_test

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/metrics"
)

func render(r *metrics.Registry) string {
	var b strings.Builder
	_, err := r.WriteTo(&b)
	Expect(err).NotTo(HaveOccurred())
	return b.String()
}

var _ = Describe("Registry", func() {
	var r *metrics.Registry
	BeforeEach(func() { r = metrics.NewRegistry() })

	It("renders counters and gauges in deterministic order with HELP and TYPE", func() {
		g := r.NewGaugeVec("z_gauge", "A gauge.", "state")
		g.With("b").Set(2)
		g.With("a").Set(1.5)
		c := r.NewCounterVec("a_total", "A counter.", "rule", "result")
		c.With("r2", "ok").Add(3)
		c.With("r1", "ok").Inc()
		c.With("r1", "failed").Inc()

		Expect(render(r)).To(Equal(`# HELP a_total A counter.
# TYPE a_total counter
a_total{rule="r1",result="failed"} 1
a_total{rule="r1",result="ok"} 1
a_total{rule="r2",result="ok"} 3
# HELP z_gauge A gauge.
# TYPE z_gauge gauge
z_gauge{state="a"} 1.5
z_gauge{state="b"} 2
`))
	})

	It("escapes backslash, quote and newline in label values and backslash and newline in help", func() {
		r.NewGaugeVec("g", "line1\nline2 \\ \"q\"", "v").With("a\\b\"c\nd").Set(1)
		Expect(render(r)).To(Equal("# HELP g line1\\nline2 \\\\ \"q\"\n# TYPE g gauge\ng{v=\"a\\\\b\\\"c\\nd\"} 1\n"))
	})

	It("renders unlabeled metrics without braces and special float values", func() {
		r.NewGauge("up", "Up.").Set(1)
		r.NewGauge("inf", "Inf.").Set(math.Inf(1))
		r.NewGauge("big", "Big.").Set(1.7e9)
		Expect(render(r)).To(And(
			ContainSubstring("\nup 1\n"),
			ContainSubstring("\ninf +Inf\n"),
			ContainSubstring("\nbig 1.7e+09\n"),
		))
	})

	It("renders histograms with cumulative buckets, +Inf, sum and count", func() {
		h := r.NewHistogramVec("d_seconds", "Duration.", []float64{0.1, 1, 10}, "kind")
		for _, v := range []float64{0.05, 0.1, 0.5, 5, 50} {
			h.With("x").Observe(v)
		}
		Expect(render(r)).To(Equal(`# HELP d_seconds Duration.
# TYPE d_seconds histogram
d_seconds_bucket{kind="x",le="0.1"} 2
d_seconds_bucket{kind="x",le="1"} 3
d_seconds_bucket{kind="x",le="10"} 4
d_seconds_bucket{kind="x",le="+Inf"} 5
d_seconds_sum{kind="x"} 55.65
d_seconds_count{kind="x"} 5
`))
	})

	It("renders unlabeled histograms and tolerates an explicit +Inf bucket", func() {
		h := r.NewHistogram("h", "H.", []float64{1, math.Inf(1)})
		h.Observe(2)
		Expect(render(r)).To(Equal("# HELP h H.\n# TYPE h histogram\nh_bucket{le=\"1\"} 0\nh_bucket{le=\"+Inf\"} 1\nh_sum 2\nh_count 1\n"))
	})

	It("exports a counter series at zero as soon as With creates it, and omits empty families", func() {
		c := r.NewCounterVec("c_total", "C.", "r")
		r.NewCounterVec("unused_total", "Unused.", "r")
		c.With("x")
		Expect(render(r)).To(Equal("# HELP c_total C.\n# TYPE c_total counter\nc_total{r=\"x\"} 0\n"))
	})

	It("ignores negative counter increments", func() {
		c := r.NewCounter("c_total", "C.")
		c.Add(2)
		c.Add(-5)
		c.Add(math.NaN())
		Expect(render(r)).To(ContainSubstring("\nc_total 2\n"))
	})

	It("lets gauges decrease", func() {
		g := r.NewGauge("g", "G.")
		g.Inc()
		g.Inc()
		g.Dec()
		Expect(render(r)).To(ContainSubstring("\ng 1\n"))
	})

	It("rejects misuse", func() {
		r.NewCounter("dup_total", "x")
		Expect(func() { r.NewGauge("dup_total", "x") }).To(Panic())
		Expect(func() { r.NewGauge("bad-name", "x") }).To(Panic())
		Expect(func() { r.NewGaugeVec("g", "x", "bad-label") }).To(Panic())
		Expect(func() { r.NewGaugeVec("g2", "x", "__reserved") }).To(Panic())
		Expect(func() { r.NewGaugeVec("g3", "x", "a", "a") }).To(Panic())
		Expect(func() { r.NewHistogramVec("h", "x", []float64{1}, "le") }).To(Panic())
		Expect(func() { r.NewHistogram("h2", "x", []float64{2, 1}) }).To(Panic())
		Expect(func() { r.NewGaugeVec("g4", "x", "a").With() }).To(Panic())
	})

	It("serves the text format with the 0.0.4 content type", func() {
		r.NewGauge("up", "Up.").Set(1)
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Header().Get("Content-Type")).To(Equal("text/plain; version=0.0.4; charset=utf-8"))
		Expect(rec.Body.String()).To(ContainSubstring("up 1\n"))
	})

	It("is safe for concurrent updates and scrapes", func() {
		c := r.NewCounterVec("c_total", "C.", "w")
		g := r.NewGauge("g", "G.")
		h := r.NewHistogram("h", "H.", []float64{1, 2})
		var wg sync.WaitGroup
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 500; i++ {
					c.With("a").Inc()
					c.With("b").Add(2)
					g.Inc()
					h.Observe(1.5)
					_ = render(r)
				}
			}()
		}
		wg.Wait()
		out := render(r)
		Expect(out).To(ContainSubstring(`c_total{w="a"} 4000`))
		Expect(out).To(ContainSubstring(`c_total{w="b"} 8000`))
		Expect(out).To(ContainSubstring("\ng 4000\n"))
		Expect(out).To(ContainSubstring("h_count 4000\n"))
	})
})
