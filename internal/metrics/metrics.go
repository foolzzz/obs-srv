// Package metrics defines the Prometheus metrics exposed at /metrics. All
// collectors live in a private registry so tests and embedders never share
// global state.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics bundles every collector. A nil *Metrics is valid and records nothing.
type Metrics struct {
	reg *prometheus.Registry

	requests        *prometheus.CounterVec
	duration        *prometheus.HistogramVec
	denied          *prometheus.CounterVec
	writes          *prometheus.CounterVec
	externalCommits prometheus.Counter
	indexNotes      prometheus.Gauge
	unresolved      *prometheus.GaugeVec
	indexLag        prometheus.Gauge
	rebuildSeconds  prometheus.Gauge
	gitErrors       *prometheus.CounterVec
	writePhase      *prometheus.HistogramVec
}

// New creates a Metrics with its own registry (plus Go runtime and process
// collectors).
func New() *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry()}
	m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_requests_total", Help: "Requests by operation, caller and HTTP status code."},
		[]string{"op", "caller", "code"})
	m.duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "obs_srv_request_duration_seconds", Help: "Request latency by operation.",
		Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}},
		[]string{"op"})
	m.denied = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_denied_total", Help: "Requests denied by zone rules or path validation."},
		[]string{"caller", "zone", "op", "reason"})
	m.writes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_write_total", Help: "Write operations by result (ok, conflict, error)."},
		[]string{"caller", "op", "result"})
	m.externalCommits = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "obs_srv_external_commits_total", Help: "Commits created for out-of-band edits."})
	m.indexNotes = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "obs_srv_index_notes", Help: "Notes in the current index snapshot."})
	m.unresolved = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "obs_srv_index_unresolved_links", Help: "Unresolved links per zone."},
		[]string{"zone"})
	m.indexLag = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "obs_srv_index_lag_seconds", Help: "Seconds since the last completed scan."})
	m.rebuildSeconds = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "obs_srv_index_rebuild_seconds", Help: "Duration of the last full index rebuild."})
	m.gitErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_git_errors_total", Help: "Failed git operations."},
		[]string{"op"})
	m.writePhase = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "obs_srv_write_phase_seconds", Help: "Time spent per write phase (lock_wait, external_precommit, write_files, git_commit, index_refresh, index_scan).",
		Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}},
		[]string{"phase"})
	m.reg.MustRegister(m.writePhase, m.requests, m.duration, m.denied, m.writes, m.externalCommits,
		m.indexNotes, m.unresolved, m.indexLag, m.rebuildSeconds, m.gitErrors,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Handler serves the registry in Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	if m == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// Request records one finished HTTP request.
func (m *Metrics) Request(op, caller, code string, seconds float64) {
	if m == nil {
		return
	}
	m.requests.WithLabelValues(op, caller, code).Inc()
	m.duration.WithLabelValues(op).Observe(seconds)
}

// Denied records a request rejected by zone rules or path validation.
func (m *Metrics) Denied(caller, zone, op, reason string) {
	if m == nil {
		return
	}
	m.denied.WithLabelValues(caller, zone, op, reason).Inc()
}

// Write records the outcome of one write operation.
func (m *Metrics) Write(caller, op, result string) {
	if m == nil {
		return
	}
	m.writes.WithLabelValues(caller, op, result).Inc()
}

// ExternalCommit counts one external-change commit.
func (m *Metrics) ExternalCommit() {
	if m == nil {
		return
	}
	m.externalCommits.Inc()
}

// GitError counts one failed git operation.
func (m *Metrics) GitError(op string) {
	if m == nil {
		return
	}
	m.gitErrors.WithLabelValues(op).Inc()
}

// SetIndex updates the index gauges. unresolved maps zone name to count; zones
// absent from the map are reset to zero by the caller passing every zone.
func (m *Metrics) SetIndex(notes int, unresolved map[string]int, lagSeconds float64) {
	if m == nil {
		return
	}
	m.indexNotes.Set(float64(notes))
	for z, n := range unresolved {
		m.unresolved.WithLabelValues(z).Set(float64(n))
	}
	m.indexLag.Set(lagSeconds)
}

// SetRebuildSeconds records the duration of a full rebuild.
func (m *Metrics) SetRebuildSeconds(s float64) {
	if m == nil {
		return
	}
	m.rebuildSeconds.Set(s)
}

// WritePhase records the duration of one phase of a write.
func (m *Metrics) WritePhase(phase string, seconds float64) {
	if m == nil {
		return
	}
	m.writePhase.WithLabelValues(phase).Observe(seconds)
}
