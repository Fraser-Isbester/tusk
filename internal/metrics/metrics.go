// Package metrics is a small in-process metrics registry that renders the
// Prometheus text exposition format (version 0.0.4). It supports counters,
// gauges and fixed-bucket histograms with labels, and has no global state.
//
// Constructors panic on programmer errors (invalid or duplicate names, wrong
// number of label values), like prometheus.MustRegister, so misuse is caught
// by the first test run rather than at scrape time.
package metrics

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ContentType is the Content-Type of the text exposition format.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

var (
	metricNameRE = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelNameRE  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// Counter is a monotonically increasing value.
type Counter interface {
	Inc()
	// Add adds v; negative and NaN values are ignored.
	Add(v float64)
}

// Gauge is a value that can go up and down.
type Gauge interface {
	Set(v float64)
	Inc()
	Dec()
	Add(v float64)
}

// Histogram counts observations into fixed buckets.
type Histogram interface {
	Observe(v float64)
}

// Registry owns a set of metric families and renders them.
type Registry struct {
	mu       sync.Mutex
	families map[string]*family
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{families: make(map[string]*family)}
}

type kind string

const (
	kindCounter   kind = "counter"
	kindGauge     kind = "gauge"
	kindHistogram kind = "histogram"
)

// family is one named metric with all of its label-value series. A single
// mutex guards the family: scrape and update rates here are far too low for
// finer locking to matter.
type family struct {
	name    string
	help    string
	kind    kind
	labels  []string
	buckets []float64 // histogram upper bounds, excluding +Inf

	mu     sync.Mutex
	series map[string]*series
}

type series struct {
	f      *family
	values []string
	val    float64  // counter / gauge
	counts []uint64 // histogram: per-bucket (non-cumulative), len(buckets)+1
	sum    float64  // histogram
	total  uint64   // histogram
}

func (r *Registry) register(name, help string, k kind, labels []string, buckets []float64) *family {
	if !metricNameRE.MatchString(name) {
		panic(fmt.Sprintf("metrics: invalid metric name %q", name))
	}
	seen := map[string]bool{}
	for _, l := range labels {
		if !labelNameRE.MatchString(l) || strings.HasPrefix(l, "__") {
			panic(fmt.Sprintf("metrics: invalid label name %q on %s", l, name))
		}
		if k == kindHistogram && l == "le" {
			panic(fmt.Sprintf("metrics: label %q is reserved on histogram %s", l, name))
		}
		if seen[l] {
			panic(fmt.Sprintf("metrics: duplicate label %q on %s", l, name))
		}
		seen[l] = true
	}
	f := &family{name: name, help: help, kind: k, labels: labels, buckets: buckets, series: make(map[string]*series)}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.families[name]; dup {
		panic(fmt.Sprintf("metrics: duplicate metric %q", name))
	}
	r.families[name] = f
	return f
}

func (f *family) with(values []string) *series {
	if len(values) != len(f.labels) {
		panic(fmt.Sprintf("metrics: %s expects %d label values, got %d", f.name, len(f.labels), len(values)))
	}
	key := strings.Join(values, "\xff")
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.series[key]
	if !ok {
		s = &series{f: f, values: append([]string(nil), values...)}
		if f.kind == kindHistogram {
			s.counts = make([]uint64, len(f.buckets)+1)
		}
		f.series[key] = s
	}
	return s
}

// CounterVec is a counter family partitioned by label values.
type CounterVec struct{ f *family }

// NewCounterVec registers a counter family. Calling With creates the series
// (at zero), so it is exported before its first increment.
func (r *Registry) NewCounterVec(name, help string, labels ...string) *CounterVec {
	return &CounterVec{r.register(name, help, kindCounter, labels, nil)}
}

// NewCounter registers an unlabeled counter.
func (r *Registry) NewCounter(name, help string) Counter {
	return r.NewCounterVec(name, help).With()
}

// With returns the counter for the given label values.
func (v *CounterVec) With(values ...string) Counter { return v.f.with(values) }

// GaugeVec is a gauge family partitioned by label values.
type GaugeVec struct{ f *family }

// NewGaugeVec registers a gauge family.
func (r *Registry) NewGaugeVec(name, help string, labels ...string) *GaugeVec {
	return &GaugeVec{r.register(name, help, kindGauge, labels, nil)}
}

// NewGauge registers an unlabeled gauge.
func (r *Registry) NewGauge(name, help string) Gauge {
	return r.NewGaugeVec(name, help).With()
}

// With returns the gauge for the given label values.
func (v *GaugeVec) With(values ...string) Gauge { return v.f.with(values) }

// HistogramVec is a histogram family partitioned by label values.
type HistogramVec struct{ f *family }

// NewHistogramVec registers a histogram family. buckets are upper bounds and
// must be strictly increasing; a trailing +Inf is implicit.
func (r *Registry) NewHistogramVec(name, help string, buckets []float64, labels ...string) *HistogramVec {
	b := append([]float64(nil), buckets...)
	if n := len(b); n > 0 && math.IsInf(b[n-1], +1) {
		b = b[:n-1]
	}
	for i, v := range b {
		if math.IsNaN(v) || math.IsInf(v, 0) || (i > 0 && v <= b[i-1]) {
			panic(fmt.Sprintf("metrics: buckets of %s must be finite and strictly increasing", name))
		}
	}
	return &HistogramVec{r.register(name, help, kindHistogram, labels, b)}
}

// NewHistogram registers an unlabeled histogram.
func (r *Registry) NewHistogram(name, help string, buckets []float64) Histogram {
	return r.NewHistogramVec(name, help, buckets).With()
}

// With returns the histogram for the given label values.
func (v *HistogramVec) With(values ...string) Histogram { return v.f.with(values) }

func (s *series) Inc() { s.Add(1) }

func (s *series) Dec() { s.Add(-1) }

func (s *series) Add(v float64) {
	if s.f.kind == kindCounter && !(v >= 0) { // also rejects NaN
		return
	}
	s.f.mu.Lock()
	s.val += v
	s.f.mu.Unlock()
}

func (s *series) Set(v float64) {
	s.f.mu.Lock()
	s.val = v
	s.f.mu.Unlock()
}

func (s *series) Observe(v float64) {
	if math.IsNaN(v) {
		return
	}
	s.f.mu.Lock()
	// First bucket whose upper bound is >= v; the last slot is +Inf.
	s.counts[sort.SearchFloat64s(s.f.buckets, v)]++
	s.sum += v
	s.total++
	s.f.mu.Unlock()
}

// WriteTo renders every family in text exposition format, ordered by metric
// name and then by label values, so output is deterministic. Families with no
// series are omitted.
func (r *Registry) WriteTo(w io.Writer) (int64, error) {
	r.mu.Lock()
	fams := make([]*family, 0, len(r.families))
	for _, f := range r.families {
		fams = append(fams, f)
	}
	r.mu.Unlock()
	sort.Slice(fams, func(i, j int) bool { return fams[i].name < fams[j].name })

	var b strings.Builder
	for _, f := range fams {
		f.render(&b)
	}
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}

func (f *family) render(b *strings.Builder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.series) == 0 {
		return
	}
	ss := make([]*series, 0, len(f.series))
	for _, s := range f.series {
		ss = append(ss, s)
	}
	sort.Slice(ss, func(i, j int) bool { return valuesLess(ss[i].values, ss[j].values) })

	b.WriteString("# HELP " + f.name + " " + helpEscaper.Replace(f.help) + "\n")
	b.WriteString("# TYPE " + f.name + " " + string(f.kind) + "\n")
	for _, s := range ss {
		if f.kind != kindHistogram {
			writeSample(b, f.name, f.labels, s.values, "", "", s.val)
			continue
		}
		var cum uint64
		for i, ub := range f.buckets {
			cum += s.counts[i]
			writeSample(b, f.name+"_bucket", f.labels, s.values, "le", formatFloat(ub), float64(cum))
		}
		cum += s.counts[len(f.buckets)]
		writeSample(b, f.name+"_bucket", f.labels, s.values, "le", "+Inf", float64(cum))
		writeSample(b, f.name+"_sum", f.labels, s.values, "", "", s.sum)
		writeSample(b, f.name+"_count", f.labels, s.values, "", "", float64(s.total))
	}
}

func valuesLess(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func writeSample(b *strings.Builder, name string, labels, values []string, extraName, extraValue string, v float64) {
	b.WriteString(name)
	if len(labels) > 0 || extraName != "" {
		b.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(l + `="` + labelEscaper.Replace(values[i]) + `"`)
		}
		if extraName != "" {
			if len(labels) > 0 {
				b.WriteByte(',')
			}
			b.WriteString(extraName + `="` + extraValue + `"`)
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(formatFloat(v))
	b.WriteByte('\n')
}

func formatFloat(v float64) string {
	switch {
	case math.IsInf(v, +1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

var (
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
)

// Handler serves the registry in text exposition format.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ContentType)
		_, _ = r.WriteTo(w)
	})
}
