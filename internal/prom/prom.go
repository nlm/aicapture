// Package prom sums up what is captured for Prometheus.
package prom

import (
	"cmp"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

const (
	// maxModels limits the combinations of agent, provider and model that get
	// series of their own, as their names come from the captured requests.
	maxModels = 300
	maxName   = 128
	// flowRetention is longer than a connection that is still watched can go
	// without an update.
	flowRetention = 5 * time.Minute
	settleTime    = 10 * time.Second
)

type model struct{ agent, provider, model string }

// Metrics counts requests, connections and what was missed. Its labels never
// have session ids or hosts, because there is no end to them.
type Metrics struct {
	registry *prometheus.Registry
	now      func() time.Time

	requests, input, cacheRead, cacheWrite, output *prometheus.CounterVec
	running                                        *prometheus.GaugeVec
	ttft, duration, speed                          *prometheus.HistogramVec
	connections, traffic, missed                   *prometheus.CounterVec
	readable                                       *prometheus.GaugeVec

	mu      sync.Mutex
	models  map[model]bool
	active  map[string]string // agents of the running requests
	flows   map[string]*flow
	settled time.Time
}

type flow struct {
	live.Flow
	since, touched time.Time
	counted        bool
	sent, received int64 // that are counted
}

func New(version string) *Metrics {
	m := &Metrics{registry: prometheus.NewRegistry(), now: time.Now, models: map[model]bool{}, active: map[string]string{}, flows: map[string]*flow{}}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "aicapture_" + name, Help: help}, labels)
		m.registry.MustRegister(c)
		return c
	}
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "aicapture_" + name, Help: help}, labels)
		m.registry.MustRegister(g)
		return g
	}
	histogram := func(name, help string, buckets ...float64) *prometheus.HistogramVec {
		h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "aicapture_" + name, Help: help, Buckets: buckets}, []string{"agent", "provider", "model", "subagent"})
		m.registry.MustRegister(h)
		return h
	}
	m.requests = counter("requests_total", "Finished inference requests. The result is ok, error, or incomplete if part of it was missed.", "agent", "provider", "model", "subagent", "code", "result")
	m.running = gauge("requests_in_progress", "Inference requests that wait for their answer or receive it.", "agent")
	m.input = counter("input_tokens_total", "Input tokens, including those read from or written to a cache.", "agent", "provider", "model", "subagent")
	m.cacheRead = counter("cache_read_tokens_total", "Input tokens that were read from a cache.", "agent", "provider", "model", "subagent")
	m.cacheWrite = counter("cache_write_tokens_total", "Input tokens that were written to a cache.", "agent", "provider", "model", "subagent")
	m.output = counter("output_tokens_total", "Output tokens, estimated if the API didn't tell.", "agent", "provider", "model", "subagent", "estimated")
	m.ttft = histogram("time_to_first_token_seconds", "Time from a request to the first token of its answer.", .1, .25, .5, 1, 1.5, 2, 3, 5, 10, 20, 30, 60, 120)
	m.duration = histogram("request_duration_seconds", "Time from a request to the end of its answer.", .5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600)
	m.speed = histogram("output_tokens_per_second", "Output speed after the first token.", 5, 10, 20, 30, 50, 75, 100, 150, 200, 300, 500, 1000)
	m.connections = counter("connections_total", "Connections, by the kind of service. One that is quiet for a minute counts again.", "agent", "destination")
	m.traffic = counter("traffic_bytes_total", "Bytes sent and received, by the kind of service.", "agent", "destination", "direction")
	m.missed = counter("missed_total", "What could not be read or was lost, by reason.", "agent", "code")
	m.readable = gauge("agent_readable", "1 if the agent's requests can be read, 0 if only its connections can be seen.", "agent")
	gauge("build_info", "The version of aicapture.", "version").WithLabelValues(version).Set(1)
	m.registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

func (m *Metrics) Handler() http.Handler {
	h := promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{MaxRequestsInFlight: 4, Timeout: 10 * time.Second})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.settle(m.now())
		m.mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

// Request takes requests that are running, and again when they are finished.
func (m *Metrics) Request(r metrics.Record) {
	m.progress(r)
	if !r.Finished {
		return
	}
	who := m.known(model{name(r.Agent), name(r.Provider), name(r.Model)})
	labels := []string{who.agent, who.provider, who.model, strconv.FormatBool(r.SubagentID != "")}
	result, code := "ok", ""
	switch {
	case r.CaptureError != "" && r.Status < 400:
		result = "incomplete"
	case r.Error != "" || r.Status >= 400:
		result = "error"
	}
	if r.Status >= 100 && r.Status <= 599 {
		code = strconv.Itoa(r.Status)
	} else if r.Status != 0 {
		code = "other"
	}
	m.requests.WithLabelValues(append(labels, code, result)...).Inc()
	count := func(c *prometheus.CounterVec, n *int64, more ...string) {
		if n != nil && *n >= 0 {
			c.WithLabelValues(append(labels, more...)...).Add(float64(*n))
		}
	}
	count(m.input, r.InputTokens)
	count(m.cacheRead, r.CacheReadTokens)
	count(m.cacheWrite, r.CacheWriteTokens)
	if r.OutputTokens != nil {
		count(m.output, r.OutputTokens, "false")
	} else {
		count(m.output, r.OutputTokensEstimated, "true")
	}
	if result != "ok" {
		return // it says nothing about the speed of the API
	}
	observe := func(h *prometheus.HistogramVec, v *float64, unit float64) {
		if v != nil && *v >= 0 {
			h.WithLabelValues(labels...).Observe(*v / unit)
		}
	}
	observe(m.ttft, r.TTFTMS, 1000)
	observe(m.duration, r.TotalMS, 1000)
	observe(m.speed, r.OutputTPS, 1)
}

func (m *Metrics) progress(r metrics.Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, running := m.active[r.ExchangeID]
	switch {
	case !r.Finished && !running:
		m.active[r.ExchangeID] = name(r.Agent)
		m.running.WithLabelValues(name(r.Agent)).Inc()
	case r.Finished && running:
		delete(m.active, r.ExchangeID)
		m.running.WithLabelValues(agent).Dec()
	}
}

func (m *Metrics) known(k model) model {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.models[k] {
		if len(m.models) >= maxModels {
			return model{k.agent, "other", "other"}
		}
		m.models[k] = true
	}
	return k
}

// Flow takes the state of a connection, as often as it changes.
func (m *Metrics) Flow(f live.Flow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	known := m.flows[f.FlowID]
	if known != nil && f.FirstSeen.After(known.LastSeen) { // another connection with the same addresses
		m.count(known)
		known = nil
	}
	if known == nil {
		known = &flow{since: now}
		m.flows[f.FlowID] = known
	}
	known.Flow, known.touched = f, now
	if now.Sub(m.settled) > time.Second {
		m.settle(now)
	}
}

// settle counts what is new. A connection whose destination isn't known yet
// waits a moment, because what is counted can't be moved to another label.
func (m *Metrics) settle(now time.Time) {
	m.settled = now
	for id, f := range m.flows {
		if f.Destination != "" && f.Destination != "other" || now.Sub(f.since) >= settleTime {
			m.count(f)
		}
		if now.Sub(f.touched) > flowRetention {
			delete(m.flows, id)
		}
	}
}

func (m *Metrics) count(f *flow) {
	agent, destination := name(f.Agent), name(cmp.Or(f.Destination, "other"))
	if !f.counted {
		f.counted = true
		m.connections.WithLabelValues(agent, destination).Inc()
	}
	m.traffic.WithLabelValues(agent, destination, "sent").Add(float64(max(0, f.BytesOut-f.sent)))
	m.traffic.WithLabelValues(agent, destination, "received").Add(float64(max(0, f.BytesIn-f.received)))
	f.sent, f.received = f.BytesOut, f.BytesIn
}

func (m *Metrics) Event(ev eventsink.Event) {
	switch ev.Type {
	case eventsink.TypeCoverage:
		readable := 0.0
		if ev.Coverage == eventsink.Decoded {
			readable = 1
		}
		m.readable.WithLabelValues(name(ev.Agent)).Set(readable)
	case eventsink.TypeDataLoss:
		m.missed.WithLabelValues(name(ev.Agent), ev.Code).Add(float64(max(1, ev.Count)))
	}
}

// name makes text from outside fit for a label.
func name(s string) string {
	return strings.ToValidUTF8(s[:min(len(s), maxName)], "")
}
