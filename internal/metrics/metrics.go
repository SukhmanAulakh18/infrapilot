// Package metrics is a tiny dependency-free Prometheus text-format exporter:
// request counters by route and status class, and a latency histogram. Labels
// are bounded (route patterns, not raw paths) so cardinality cannot be
// inflated by a client.
package metrics

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

var buckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}

type Registry struct {
	mu     sync.Mutex
	reqs   map[string]uint64 // "route|class" -> count
	hist   map[string]*hist  // route -> histogram
	start  time.Time
	gauges map[string]float64
	counts map[string]uint64
}

type hist struct {
	counts []uint64
	sum    float64
	n      uint64
}

func New() *Registry {
	return &Registry{reqs: map[string]uint64{}, hist: map[string]*hist{}, start: time.Now(), gauges: map[string]float64{}, counts: map[string]uint64{}}
}

// SetGauge sets a named gauge (name must be a valid metric name).
func (r *Registry) SetGauge(name string, v float64) {
	r.mu.Lock()
	r.gauges[name] = v
	r.mu.Unlock()
}

// Add increments a named counter (name must be a valid metric name ending in _total).
func (r *Registry) Add(name string, n uint64) {
	r.mu.Lock()
	r.counts[name] += n
	r.mu.Unlock()
}

// Seed makes a counter appear at 0, so increase() and absent() behave from the
// first scrape instead of only after the first event.
func (r *Registry) Seed(names ...string) {
	r.mu.Lock()
	for _, n := range names {
		if _, ok := r.counts[n]; !ok {
			r.counts[n] = 0
		}
	}
	r.mu.Unlock()
}

func (r *Registry) observe(route string, status int, d time.Duration) {
	class := fmt.Sprintf("%dxx", status/100)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs[route+"|"+class]++
	h := r.hist[route]
	if h == nil {
		h = &hist{counts: make([]uint64, len(buckets))}
		r.hist[route] = h
	}
	s := d.Seconds()
	for i, b := range buckets {
		if s <= b {
			h.counts[i]++
		}
	}
	h.sum += s
	h.n++
}

type rec struct {
	http.ResponseWriter
	status int
}

func (w *rec) WriteHeader(c int) { w.status = c; w.ResponseWriter.WriteHeader(c) }

// Middleware records every request. Unmatched routes share one label.
func (r *Registry) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t := time.Now()
		rw := &rec{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, req)
		route := req.Pattern
		if route == "" {
			route = "unmatched"
		}
		r.observe(route, rw.status, time.Since(t))
	})
}

// Handler serves the exposition format.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var b strings.Builder
		b.WriteString("# HELP infrapilot_http_requests_total HTTP requests by route and status class.\n# TYPE infrapilot_http_requests_total counter\n")
		keys := make([]string, 0, len(r.reqs))
		for k := range r.reqs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			route, class, _ := strings.Cut(k, "|")
			fmt.Fprintf(&b, "infrapilot_http_requests_total{route=%q,class=%q} %d\n", route, class, r.reqs[k])
		}
		b.WriteString("# HELP infrapilot_http_request_duration_seconds Request latency.\n# TYPE infrapilot_http_request_duration_seconds histogram\n")
		routes := make([]string, 0, len(r.hist))
		for k := range r.hist {
			routes = append(routes, k)
		}
		sort.Strings(routes)
		for _, route := range routes {
			h := r.hist[route]
			for i, le := range buckets {
				fmt.Fprintf(&b, "infrapilot_http_request_duration_seconds_bucket{route=%q,le=\"%g\"} %d\n", route, le, h.counts[i])
			}
			fmt.Fprintf(&b, "infrapilot_http_request_duration_seconds_bucket{route=%q,le=\"+Inf\"} %d\n", route, h.n)
			fmt.Fprintf(&b, "infrapilot_http_request_duration_seconds_sum{route=%q} %g\n", route, h.sum)
			fmt.Fprintf(&b, "infrapilot_http_request_duration_seconds_count{route=%q} %d\n", route, h.n)
		}
		fmt.Fprintf(&b, "# TYPE infrapilot_uptime_seconds gauge\ninfrapilot_uptime_seconds %d\n", int(time.Since(r.start).Seconds()))
		gn := make([]string, 0, len(r.gauges))
		for k := range r.gauges {
			gn = append(gn, k)
		}
		sort.Strings(gn)
		for _, k := range gn {
			fmt.Fprintf(&b, "# TYPE %s gauge\n%s %g\n", k, k, r.gauges[k])
		}
		cn := make([]string, 0, len(r.counts))
		for k := range r.counts {
			cn = append(cn, k)
		}
		sort.Strings(cn)
		for _, k := range cn {
			fmt.Fprintf(&b, "# TYPE %s counter\n%s %d\n", k, k, r.counts[k])
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(b.String()))
	})
}
