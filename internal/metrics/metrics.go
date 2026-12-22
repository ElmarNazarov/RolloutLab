// Package metrics is a small, dependency-free Prometheus text-format registry for the control plane
// and workers (RL-NFR-08, §13 alerts, §17.3 counters, durations and queue depth). It supports
// counters, gauges, histograms and gauges collected at scrape time. Label values that come from
// tenants (project ids) go through a Limiter so the series count stays bounded (§17.3: no
// unbounded labels); no label ever carries payload, prompt or secret material.
package metrics

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Type is a Prometheus metric family type.
type Type string

const (
	TypeCounter   Type = "counter"
	TypeGauge     Type = "gauge"
	TypeHistogram Type = "histogram"
)

// Sample is one collected series: label values in the family's label order and the value.
type Sample struct {
	Labels []string
	Value  float64
}

// Registry holds metric families and writes them in the Prometheus text format 0.0.4.
type Registry struct {
	mu       sync.Mutex
	families map[string]*family
}

type family struct {
	name, help string
	typ        Type
	labels     []string
	buckets    []float64 // histograms only

	mu      sync.Mutex
	series  map[string]*series
	collect func() []Sample
}

type series struct {
	labels []string
	value  float64  // counter and gauge
	counts []uint64 // histogram: per bucket (non-cumulative)
	sum    float64  // histogram
	count  uint64   // histogram
}

func NewRegistry() *Registry { return &Registry{families: map[string]*family{}} }

func (r *Registry) add(f *family) *family {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.families[f.name]; dup {
		panic("metrics: family registered twice: " + f.name)
	}
	f.series = map[string]*series{}
	r.families[f.name] = f
	if len(f.labels) == 0 && f.collect == nil && f.typ != TypeHistogram {
		f.series[""] = &series{}
	}
	return f
}

// CounterVec is a monotonically increasing counter with labels.
type CounterVec struct{ f *family }

// GaugeVec is a gauge with labels.
type GaugeVec struct{ f *family }

// HistogramVec is a histogram with labels and fixed buckets.
type HistogramVec struct{ f *family }

func (r *Registry) Counter(name, help string, labels ...string) *CounterVec {
	return &CounterVec{r.add(&family{name: name, help: help, typ: TypeCounter, labels: labels})}
}

func (r *Registry) Gauge(name, help string, labels ...string) *GaugeVec {
	return &GaugeVec{r.add(&family{name: name, help: help, typ: TypeGauge, labels: labels})}
}

func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) *HistogramVec {
	b := append([]float64(nil), buckets...)
	sort.Float64s(b)
	return &HistogramVec{r.add(&family{name: name, help: help, typ: TypeHistogram, labels: labels, buckets: b})}
}

// Collect registers a family whose samples fn returns at every scrape (e.g. queue depth read from
// the metadata store). fn must bound its own work and label values.
func (r *Registry) Collect(name, help string, typ Type, labels []string, fn func() []Sample) {
	r.add(&family{name: name, help: help, typ: typ, labels: labels, collect: fn})
}

func (f *family) get(lv []string) *series {
	if len(lv) != len(f.labels) {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", f.name, len(f.labels), len(lv)))
	}
	k := strings.Join(lv, "\xff")
	s, ok := f.series[k]
	if !ok {
		s = &series{labels: append([]string(nil), lv...)}
		if f.typ == TypeHistogram {
			s.counts = make([]uint64, len(f.buckets))
		}
		f.series[k] = s
	}
	return s
}

func (c *CounterVec) Add(v float64, lv ...string) {
	if v < 0 {
		panic("metrics: counter decreased: " + c.f.name)
	}
	c.f.mu.Lock()
	c.f.get(lv).value += v
	c.f.mu.Unlock()
}

func (c *CounterVec) Inc(lv ...string) { c.Add(1, lv...) }

func (g *GaugeVec) Set(v float64, lv ...string) {
	g.f.mu.Lock()
	g.f.get(lv).value = v
	g.f.mu.Unlock()
}

func (h *HistogramVec) Observe(v float64, lv ...string) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	s := h.f.get(lv)
	for i, b := range h.f.buckets {
		if v <= b {
			s.counts[i]++
			break
		}
	}
	s.sum += v
	s.count++
}

// WriteText writes every family, sorted by name, series sorted by label values.
func (r *Registry) WriteText(w io.Writer) error {
	r.mu.Lock()
	names := make([]string, 0, len(r.families))
	for n := range r.families {
		names = append(names, n)
	}
	fams := make([]*family, 0, len(names))
	sort.Strings(names)
	for _, n := range names {
		fams = append(fams, r.families[n])
	}
	r.mu.Unlock()
	var b strings.Builder
	for _, f := range fams {
		f.write(&b)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func (f *family) write(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", f.name, escapeHelp(f.help), f.name, f.typ)
	if f.collect != nil {
		samples := f.collect()
		sort.Slice(samples, func(i, j int) bool {
			return strings.Join(samples[i].Labels, "\xff") < strings.Join(samples[j].Labels, "\xff")
		})
		for _, s := range samples {
			if len(s.Labels) != len(f.labels) {
				continue
			}
			fmt.Fprintf(b, "%s%s %s\n", f.name, labelText(f.labels, s.Labels, "", ""), num(s.Value))
		}
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.series))
	for k := range f.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := f.series[k]
		if f.typ != TypeHistogram {
			fmt.Fprintf(b, "%s%s %s\n", f.name, labelText(f.labels, s.labels, "", ""), num(s.value))
			continue
		}
		var cum uint64
		for i, le := range f.buckets {
			cum += s.counts[i]
			fmt.Fprintf(b, "%s_bucket%s %d\n", f.name, labelText(f.labels, s.labels, "le", num(le)), cum)
		}
		fmt.Fprintf(b, "%s_bucket%s %d\n", f.name, labelText(f.labels, s.labels, "le", "+Inf"), s.count)
		fmt.Fprintf(b, "%s_sum%s %s\n", f.name, labelText(f.labels, s.labels, "", ""), num(s.sum))
		fmt.Fprintf(b, "%s_count%s %d\n", f.name, labelText(f.labels, s.labels, "", ""), s.count)
	}
}

func labelText(names, values []string, extraName, extraValue string) string {
	if len(names) == 0 && extraName == "" {
		return ""
	}
	parts := make([]string, 0, len(names)+1)
	for i, n := range names {
		parts = append(parts, n+"=\""+escapeLabel(values[i])+"\"")
	}
	if extraName != "" {
		parts = append(parts, extraName+"=\""+extraValue+"\"")
	}
	return "{" + strings.Join(parts, ",") + "}"
}

var labelEscaper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n")
var helpEscaper = strings.NewReplacer("\\", "\\\\", "\n", "\\n")

func escapeLabel(s string) string { return labelEscaper.Replace(s) }
func escapeHelp(s string) string  { return helpEscaper.Replace(s) }

func num(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// Handler serves the registry (GET and HEAD only).
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = r.WriteText(w)
	})
}

// Overflow is the label value every value beyond a Limiter's bound maps to.
const Overflow = "_other"

// MaxLabelLength caps one label value (longer tenant ids are truncated).
const MaxLabelLength = 64

// Limiter bounds the distinct values of a tenant-derived label: the first max values keep their own
// series, every later value is reported as Overflow (§17.3).
type Limiter struct {
	mu   sync.Mutex
	max  int
	seen map[string]bool
}

func NewLimiter(max int) *Limiter { return &Limiter{max: max, seen: map[string]bool{}} }

func (l *Limiter) Value(v string) string {
	if v == "" {
		return "unknown"
	}
	if len(v) > MaxLabelLength {
		v = v[:MaxLabelLength]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen[v] {
		return v
	}
	if len(l.seen) >= l.max {
		return Overflow
	}
	l.seen[v] = true
	return v
}
