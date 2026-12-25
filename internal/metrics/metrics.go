// Package metrics is a small Prometheus text-format registry for Aether's
// off-chain services. It uses only the standard library: counters,
// gauges and histograms, labelled series, and an HTTP handler that
// writes exposition format 0.0.4.
//
// Services expose it only when --metrics-addr is set. The listen address
// is rewritten to loopback when the host is empty, and a non-loopback
// host is refused, so a metrics port is never published by accident.
package metrics

import (
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultLatencyBuckets are seconds, covering a fast local check through
// a settle that waits out the exact scheme's 600s window.
var DefaultLatencyBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600,
}

// Registry holds the series one process exposes.
type Registry struct {
	mu      sync.Mutex
	metrics []metric
	byName  map[string]metric
}

type metric interface {
	metricName() string
	write(w io.Writer)
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{byName: map[string]metric{}}
}

func (r *Registry) add(m metric) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byName[m.metricName()]; exists {
		panic("metrics: duplicate name " + m.metricName())
	}
	r.byName[m.metricName()] = m
	r.metrics = append(r.metrics, m)
}

// Handler serves GET /metrics (and GET /) as Prometheus text.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/metrics" && req.URL.Path != "/" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r.WriteText(w)
	})
}

// WriteText writes the registry in Prometheus text format.
func (r *Registry) WriteText(w io.Writer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	ms := append([]metric(nil), r.metrics...)
	r.mu.Unlock()
	for _, m := range ms {
		m.write(w)
	}
}

// Gather returns the current exposition text. Tests use it.
func (r *Registry) Gather() string {
	var b strings.Builder
	r.WriteText(&b)
	return b.String()
}

// Counter is a monotonically increasing float64.
type Counter struct {
	mu   sync.Mutex
	val  float64
	name string
	help string
}

// Counter registers (or returns) an unlabelled counter.
func (r *Registry) Counter(name, help string) *Counter {
	if r == nil {
		return &Counter{name: name, help: help}
	}
	r.mu.Lock()
	if existing, ok := r.byName[name]; ok {
		r.mu.Unlock()
		c, _ := existing.(*Counter)
		return c
	}
	r.mu.Unlock()
	c := &Counter{name: name, help: help}
	r.add(c)
	return c
}

func (c *Counter) metricName() string { return c.name }

// Inc adds 1.
func (c *Counter) Inc() { c.Add(1) }

// Add adds v. Negative values are ignored.
func (c *Counter) Add(v float64) {
	if c == nil || v < 0 {
		return
	}
	c.mu.Lock()
	c.val += v
	c.mu.Unlock()
}

func (c *Counter) write(w io.Writer) {
	c.mu.Lock()
	v := c.val
	c.mu.Unlock()
	writeHelpType(w, c.name, c.help, "counter")
	fmt.Fprintf(w, "%s %s\n", c.name, formatFloat(v))
}

// CounterVec is a counter partitioned by a fixed set of label names.
type CounterVec struct {
	name   string
	help   string
	labels []string
	mu     sync.Mutex
	series map[string]*labeledCounter
}

type labeledCounter struct {
	values []string
	val    float64
}

// CounterVec registers a labelled counter. labelNames is copied.
func (r *Registry) CounterVec(name, help string, labelNames ...string) *CounterVec {
	if r == nil {
		return &CounterVec{name: name, help: help, labels: append([]string(nil), labelNames...), series: map[string]*labeledCounter{}}
	}
	r.mu.Lock()
	if existing, ok := r.byName[name]; ok {
		r.mu.Unlock()
		c, _ := existing.(*CounterVec)
		return c
	}
	r.mu.Unlock()
	c := &CounterVec{
		name:   name,
		help:   help,
		labels: append([]string(nil), labelNames...),
		series: map[string]*labeledCounter{},
	}
	r.add(c)
	return c
}

func (c *CounterVec) metricName() string { return c.name }

// Inc adds 1 to the series named by labelValues.
func (c *CounterVec) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Add adds v to the series named by labelValues.
func (c *CounterVec) Add(v float64, labelValues ...string) {
	if c == nil || v < 0 {
		return
	}
	if len(labelValues) != len(c.labels) {
		return
	}
	key := strings.Join(labelValues, "\xff")
	c.mu.Lock()
	s := c.series[key]
	if s == nil {
		s = &labeledCounter{values: append([]string(nil), labelValues...)}
		c.series[key] = s
	}
	s.val += v
	c.mu.Unlock()
}

func (c *CounterVec) write(w io.Writer) {
	c.mu.Lock()
	rows := make([]*labeledCounter, 0, len(c.series))
	for _, s := range c.series {
		cp := *s
		cp.values = append([]string(nil), s.values...)
		rows = append(rows, &cp)
	}
	c.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool {
		return strings.Join(rows[i].values, "\xff") < strings.Join(rows[j].values, "\xff")
	})
	writeHelpType(w, c.name, c.help, "counter")
	for _, s := range rows {
		fmt.Fprintf(w, "%s%s %s\n", c.name, formatLabels(c.labels, s.values), formatFloat(s.val))
	}
}

// Gauge is a value that can go up or down.
type Gauge struct {
	mu   sync.Mutex
	val  float64
	name string
	help string
}

// Gauge registers an unlabelled gauge.
func (r *Registry) Gauge(name, help string) *Gauge {
	if r == nil {
		return &Gauge{name: name, help: help}
	}
	r.mu.Lock()
	if existing, ok := r.byName[name]; ok {
		r.mu.Unlock()
		g, _ := existing.(*Gauge)
		return g
	}
	r.mu.Unlock()
	g := &Gauge{name: name, help: help}
	r.add(g)
	return g
}

func (g *Gauge) metricName() string { return g.name }

// Set stores v.
func (g *Gauge) Set(v float64) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.val = v
	g.mu.Unlock()
}

func (g *Gauge) write(w io.Writer) {
	g.mu.Lock()
	v := g.val
	g.mu.Unlock()
	writeHelpType(w, g.name, g.help, "gauge")
	fmt.Fprintf(w, "%s %s\n", g.name, formatFloat(v))
}

// Histogram is a cumulative histogram with a fixed bucket set.
type Histogram struct {
	name    string
	help    string
	buckets []float64
	mu      sync.Mutex
	counts  []uint64
	sum     float64
	count   uint64
}

// Histogram registers an unlabelled histogram. buckets must be sorted
// ascending; +Inf is added automatically. Empty buckets uses
// DefaultLatencyBuckets.
func (r *Registry) Histogram(name, help string, buckets []float64) *Histogram {
	if len(buckets) == 0 {
		buckets = DefaultLatencyBuckets
	}
	h := &Histogram{
		name:    name,
		help:    help,
		buckets: append([]float64(nil), buckets...),
		counts:  make([]uint64, len(buckets)),
	}
	if r == nil {
		return h
	}
	r.mu.Lock()
	if existing, ok := r.byName[name]; ok {
		r.mu.Unlock()
		got, _ := existing.(*Histogram)
		return got
	}
	r.mu.Unlock()
	r.add(h)
	return h
}

func (h *Histogram) metricName() string { return h.name }

// Observe records v (seconds, typically).
func (h *Histogram) Observe(v float64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.sum += v
	h.count++
	for i, b := range h.buckets {
		if v <= b {
			h.counts[i]++
		}
	}
	h.mu.Unlock()
}

// ObserveDuration records time.Since(start).
func (h *Histogram) ObserveDuration(start time.Time) {
	h.Observe(time.Since(start).Seconds())
}

func (h *Histogram) write(w io.Writer) {
	h.mu.Lock()
	counts := append([]uint64(nil), h.counts...)
	sum := h.sum
	count := h.count
	buckets := h.buckets
	h.mu.Unlock()
	writeHelpType(w, h.name, h.help, "histogram")
	var cumulative uint64
	for i, b := range buckets {
		cumulative = counts[i]
		fmt.Fprintf(w, "%s_bucket{le=%q} %d\n", h.name, formatFloat(b), cumulative)
	}
	fmt.Fprintf(w, "%s_bucket{le=%q} %d\n", h.name, "+Inf", count)
	fmt.Fprintf(w, "%s_sum %s\n", h.name, formatFloat(sum))
	fmt.Fprintf(w, "%s_count %d\n", h.name, count)
}

func writeHelpType(w io.Writer, name, help, typ string) {
	if help != "" {
		fmt.Fprintf(w, "# HELP %s %s\n", name, escapeHelp(help))
	}
	fmt.Fprintf(w, "# TYPE %s %s\n", name, typ)
}

func formatLabels(names, values []string) string {
	if len(names) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, n := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(n)
		b.WriteString(`="`)
		b.WriteString(escapeLabel(values[i]))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

func escapeLabel(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func escapeHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

func formatFloat(v float64) string {
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	if math.IsInf(v, -1) {
		return "-Inf"
	}
	if v == float64(int64(v)) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// SanitizeLabel keeps a label value to a short, bounded token so a
// caller-controlled string cannot explode cardinality.
func SanitizeLabel(s string, max int) string {
	if max <= 0 {
		max = 64
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= max {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// NormalizeListenAddr turns --metrics-addr into a loopback listen
// address. Empty stays empty (metrics off). A bare port becomes
// 127.0.0.1:<port>. A non-loopback host is refused.
func NormalizeListenAddr(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if _, convErr := strconv.Atoi(addr); convErr == nil {
			return net.JoinHostPort("127.0.0.1", addr), nil
		}
		return "", fmt.Errorf("--metrics-addr %q: %w", addr, err)
	}
	if port == "" {
		return "", fmt.Errorf("--metrics-addr %q: missing port", addr)
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("--metrics-addr %q: must be a loopback address", addr)
		}
	}
	return net.JoinHostPort(host, port), nil
}

// Start serves handler on addr when addr is non-empty. The returned
// server is nil when metrics are off. Listen happens before return so a
// bind failure is visible at start.
func Start(addr string, handler http.Handler) (*http.Server, error) {
	norm, err := NormalizeListenAddr(addr)
	if err != nil {
		return nil, err
	}
	if norm == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", norm)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Addr:              norm,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return srv, nil
}
