// Package metrics is a tiny Prometheus registry and text exposition (format 0.0.4), written by hand so that Vinaire
// takes no new dependency for an optional endpoint (Roadmap Phase 117).
//
// Rules this package keeps:
//   - Label values come from the caller's fixed enums or the matched route PATTERN, never from request data; every
//     value is additionally cut to maxLabelLen and escaped on output.
//   - The number of distinct label sets of one metric is capped (DefaultMaxSeries); the rest are folded into one
//     "other" label set, so memory and the size of a scrape stay bounded whatever a caller passes.
//   - Everything is safe for concurrent use.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// DefaultMaxSeries is how many distinct label sets one metric keeps before folding the rest into "other".
const DefaultMaxSeries = 256

// OtherLabel is the value every label of the folded-away label set carries.
const OtherLabel = "other"

const maxLabelLen = 96

// Registry holds the metrics and renders them.
type Registry struct {
	mu         sync.Mutex
	families   map[string]*family
	collectors []func(*Emitter)
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{families: map[string]*family{}} }

type kind int

const (
	kindCounter kind = iota
	kindGauge
	kindHistogram
)

func (k kind) String() string {
	switch k {
	case kindCounter:
		return "counter"
	case kindGauge:
		return "gauge"
	}
	return "histogram"
}

type family struct {
	name, help string
	kind       kind
	labels     []string
	buckets    []float64
	maxSeries  int

	mu     sync.Mutex
	series map[string]*series
}

type series struct {
	values []string
	val    float64  // counter / gauge
	counts []uint64 // histogram: per bucket (non-cumulative), last = +Inf
	sum    float64  // histogram
	n      uint64   // histogram
}

func (r *Registry) register(f *family) *family {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.families[f.name]; dup {
		panic("metrics: duplicate metric " + f.name)
	}
	f.series = map[string]*series{}
	if f.maxSeries == 0 {
		f.maxSeries = DefaultMaxSeries
	}
	r.families[f.name] = f
	return f
}

// get finds or creates the series (it returns with f.mu HELD: the caller updates the series and unlocks) for the label values. Missing values are padded, extra ones dropped, and when the
// metric is full a new label set becomes the shared "other" one.
func (f *family) get(values []string) *series {
	vals := make([]string, len(f.labels))
	for i := range vals {
		if i < len(values) {
			vals[i] = clean(values[i])
		}
	}
	key := strings.Join(vals, "\xff")
	f.mu.Lock() // the caller holds it
	s, ok := f.series[key]
	if ok {
		return s
	}
	if len(f.series) >= f.maxSeries {
		for i := range vals {
			vals[i] = OtherLabel
		}
		key = strings.Join(vals, "\xff")
		if s, ok = f.series[key]; ok {
			return s
		}
	}
	s = &series{values: vals}
	if f.kind == kindHistogram {
		s.counts = make([]uint64, len(f.buckets)+1)
	}
	f.series[key] = s
	return s
}

func clean(v string) string {
	if len(v) > maxLabelLen {
		v = v[:maxLabelLen]
	}
	return strings.ToValidUTF8(v, "?")
}

// CounterVec is a counter with labels.
type CounterVec struct{ f *family }

// NewCounterVec registers a counter. A counter's name should end in _total.
func (r *Registry) NewCounterVec(name, help string, labels ...string) *CounterVec {
	return &CounterVec{r.register(&family{name: name, help: help, kind: kindCounter, labels: labels})}
}

// Add adds v (v >= 0) to the counter for the label values; Add(0, ...) only creates the series.
func (c *CounterVec) Add(v float64, values ...string) {
	s := c.f.get(values)
	if v > 0 {
		s.val += v
	}
	c.f.mu.Unlock()
}

// Inc adds one to the counter for the label values.
func (c *CounterVec) Inc(values ...string) {
	s := c.f.get(values)
	s.val++
	c.f.mu.Unlock()
}

// GaugeVec is a gauge with labels.
type GaugeVec struct{ f *family }

// NewGaugeVec registers a gauge.
func (r *Registry) NewGaugeVec(name, help string, labels ...string) *GaugeVec {
	return &GaugeVec{r.register(&family{name: name, help: help, kind: kindGauge, labels: labels})}
}

// Set sets the gauge for the label values.
func (g *GaugeVec) Set(v float64, values ...string) {
	s := g.f.get(values)
	s.val = v
	g.f.mu.Unlock()
}

// HistogramVec is a histogram with fixed buckets and labels.
type HistogramVec struct{ f *family }

// DefBuckets suit an HTTP API: from 5 ms to a minute.
var DefBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

// NewHistogramVec registers a histogram; buckets must be sorted ascending.
func (r *Registry) NewHistogramVec(name, help string, buckets []float64, labels ...string) *HistogramVec {
	b := append([]float64(nil), buckets...)
	sort.Float64s(b)
	return &HistogramVec{r.register(&family{name: name, help: help, kind: kindHistogram, labels: labels, buckets: b})}
}

// Observe records one value.
func (h *HistogramVec) Observe(v float64, values ...string) {
	s := h.f.get(values)
	i := sort.SearchFloat64s(h.f.buckets, v) // first bucket with bound >= v
	s.counts[i]++
	s.sum += v
	s.n++
	h.f.mu.Unlock()
}

// Emitter is what a collector uses to report values computed at scrape time.
type Emitter struct {
	w   io.Writer
	err error
}

func (e *Emitter) emit(name, help, typ string, v float64) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintf(e.w, "# HELP %s %s\n# TYPE %s %s\n%s %s\n", name, escapeHelp(help), name, typ, name, formatFloat(v))
}

// Gauge reports a gauge.
func (e *Emitter) Gauge(name, help string, v float64) { e.emit(name, help, "gauge", v) }

// Counter reports a counter.
func (e *Emitter) Counter(name, help string, v float64) { e.emit(name, help, "counter", v) }

// CounterSet reports one counter with one label, a value per entry of values (which fixes the order and the only
// label values there can be).
func (e *Emitter) CounterSet(name, help, label string, values []string, v map[string]uint64) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintf(e.w, "# HELP %s %s\n# TYPE %s counter\n", name, escapeHelp(help), name)
	for _, l := range values {
		if e.err != nil {
			return
		}
		_, e.err = fmt.Fprintf(e.w, "%s{%s=\"%s\"} %d\n", name, label, l, v[l])
	}
}

// AddCollector registers a function run at every scrape. The function must be quick and must not block.
func (r *Registry) AddCollector(fn func(*Emitter)) {
	r.mu.Lock()
	r.collectors = append(r.collectors, fn)
	r.mu.Unlock()
}

// WriteText renders every metric in the text exposition format, in a stable order.
func (r *Registry) WriteText(w io.Writer) error {
	r.mu.Lock()
	fams := make([]*family, 0, len(r.families))
	for _, f := range r.families {
		fams = append(fams, f)
	}
	colls := append([]func(*Emitter){}, r.collectors...)
	r.mu.Unlock()
	sort.Slice(fams, func(i, j int) bool { return fams[i].name < fams[j].name })

	var b strings.Builder
	for _, f := range fams {
		f.render(&b)
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	e := &Emitter{w: w}
	for _, c := range colls {
		c(e)
	}
	return e.err
}

func (f *family) render(b *strings.Builder) {
	f.mu.Lock()
	snap := make([]series, 0, len(f.series))
	for _, s := range f.series {
		c := *s
		c.counts = append([]uint64(nil), s.counts...)
		snap = append(snap, c)
	}
	f.mu.Unlock()
	sort.Slice(snap, func(i, j int) bool {
		return strings.Join(snap[i].values, "\xff") < strings.Join(snap[j].values, "\xff")
	})
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", f.name, escapeHelp(f.help), f.name, f.kind)
	for _, s := range snap {
		switch f.kind {
		case kindHistogram:
			var cum uint64
			for i, le := range f.buckets {
				cum += s.counts[i]
				fmt.Fprintf(b, "%s_bucket%s %d\n", f.name, labelText(f.labels, s.values, "le", formatFloat(le)), cum)
			}
			cum += s.counts[len(f.buckets)]
			fmt.Fprintf(b, "%s_bucket%s %d\n", f.name, labelText(f.labels, s.values, "le", "+Inf"), cum)
			fmt.Fprintf(b, "%s_sum%s %s\n", f.name, labelText(f.labels, s.values, "", ""), formatFloat(s.sum))
			fmt.Fprintf(b, "%s_count%s %d\n", f.name, labelText(f.labels, s.values, "", ""), s.n)
		default:
			fmt.Fprintf(b, "%s%s %s\n", f.name, labelText(f.labels, s.values, "", ""), formatFloat(s.val))
		}
	}
}

func labelText(names, values []string, extraName, extraValue string) string {
	if len(names) == 0 && extraName == "" {
		return ""
	}
	parts := make([]string, 0, len(names)+1)
	for i, n := range names {
		parts = append(parts, n+`="`+escapeLabel(values[i])+`"`)
	}
	if extraName != "" {
		parts = append(parts, extraName+`="`+escapeLabel(extraValue)+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func escapeLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(s)
}

func escapeHelp(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(s)
}

func formatFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
