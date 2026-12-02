package httpapi

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var latencyBuckets = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5}

type histData struct {
	buckets []uint64
	count   uint64
	sum     float64
}

// Metrics collects lightweight Prometheus-compatible HTTP and search latency metrics.
type Metrics struct {
	mu           sync.Mutex
	httpCounts   map[string]uint64
	httpLat      map[string]*histData
	searchCounts map[string]uint64
	searchLat    *histData
}

// NewMetrics creates a zeroed Metrics collector.
func NewMetrics() *Metrics {
	return &Metrics{
		httpCounts:   make(map[string]uint64),
		httpLat:      make(map[string]*histData),
		searchCounts: make(map[string]uint64),
		searchLat:    &histData{buckets: make([]uint64, len(latencyBuckets))},
	}
}

func (m *Metrics) ObserveHTTP(route string, status int, d time.Duration) {
	sec := d.Seconds()
	key := fmt.Sprintf("%s|%d", route, status)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpCounts[key]++
	h, ok := m.httpLat[route]
	if !ok {
		h = &histData{buckets: make([]uint64, len(latencyBuckets))}
		m.httpLat[route] = h
	}
	observeHist(h, sec)
}

func (m *Metrics) ObserveSearch(mode string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.searchCounts[mode]++
	observeHist(m.searchLat, d.Seconds())
}

func observeHist(h *histData, sec float64) {
	h.count++
	h.sum += sec
	for i, bound := range latencyBuckets {
		if sec <= bound {
			h.buckets[i]++
		}
	}
}

// RenderPrometheus formats metrics in Prometheus text exposition v0.0.4.
func (m *Metrics) RenderPrometheus() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var b strings.Builder
	b.WriteString("# HELP shamela_http_requests_total Total HTTP requests handled by shamela-engine.\n")
	b.WriteString("# TYPE shamela_http_requests_total counter\n")
	reqKeys := make([]string, 0, len(m.httpCounts))
	for k := range m.httpCounts {
		reqKeys = append(reqKeys, k)
	}
	sort.Strings(reqKeys)
	for _, k := range reqKeys {
		parts := strings.SplitN(k, "|", 2)
		fmt.Fprintf(&b, "shamela_http_requests_total{route=%q,status=%q} %d\n", parts[0], parts[1], m.httpCounts[k])
	}

	b.WriteString("# HELP shamela_http_request_duration_seconds HTTP request latency in seconds.\n")
	b.WriteString("# TYPE shamela_http_request_duration_seconds histogram\n")
	routes := make([]string, 0, len(m.httpLat))
	for r := range m.httpLat {
		routes = append(routes, r)
	}
	sort.Strings(routes)
	for _, r := range routes {
		h := m.httpLat[r]
		for i, bound := range latencyBuckets {
			fmt.Fprintf(&b, "shamela_http_request_duration_seconds_bucket{route=%q,le=\"%g\"} %d\n", r, bound, h.buckets[i])
		}
		fmt.Fprintf(&b, "shamela_http_request_duration_seconds_bucket{route=%q,le=\"+Inf\"} %d\n", r, h.count)
		fmt.Fprintf(&b, "shamela_http_request_duration_seconds_sum{route=%q} %.6f\n", r, h.sum)
		fmt.Fprintf(&b, "shamela_http_request_duration_seconds_count{route=%q} %d\n", r, h.count)
	}

	b.WriteString("# HELP shamela_search_queries_total Total search queries executed.\n")
	b.WriteString("# TYPE shamela_search_queries_total counter\n")
	modes := make([]string, 0, len(m.searchCounts))
	for k := range m.searchCounts {
		modes = append(modes, k)
	}
	sort.Strings(modes)
	for _, mode := range modes {
		fmt.Fprintf(&b, "shamela_search_queries_total{mode=%q} %d\n", mode, m.searchCounts[mode])
	}

	b.WriteString("# HELP shamela_search_duration_seconds Search query execution latency in seconds.\n")
	b.WriteString("# TYPE shamela_search_duration_seconds histogram\n")
	for i, bound := range latencyBuckets {
		fmt.Fprintf(&b, "shamela_search_duration_seconds_bucket{le=\"%g\"} %d\n", bound, m.searchLat.buckets[i])
	}
	fmt.Fprintf(&b, "shamela_search_duration_seconds_bucket{le=\"+Inf\"} %d\n", m.searchLat.count)
	fmt.Fprintf(&b, "shamela_search_duration_seconds_sum %.6f\n", m.searchLat.sum)
	fmt.Fprintf(&b, "shamela_search_duration_seconds_count %d\n", m.searchLat.count)

	return b.String()
}
