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
	indexNotes      *prometheus.GaugeVec
	unresolved      *prometheus.GaugeVec
	indexLag        *prometheus.GaugeVec
	rebuildSeconds  *prometheus.GaugeVec
	authFailures    *prometheus.CounterVec
	catalogChanges  *prometheus.CounterVec
	catalogRefresh  *prometheus.CounterVec
	adminRequests   *prometheus.CounterVec
	adminAuthFails  prometheus.Counter
	gitErrors       *prometheus.CounterVec
	writePhase      *prometheus.HistogramVec
	searches        *prometheus.CounterVec
}

// New creates a Metrics with its own registry (plus Go runtime and process
// collectors).
func New() *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry()}
	m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_requests_total", Help: "Requests by operation, caller, vault and HTTP status code. Vault is - when none was selected and * for a search over several vaults."},
		[]string{"op", "caller", "vault", "code"})
	m.duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "obs_srv_request_duration_seconds", Help: "Request latency by operation and vault.",
		Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}},
		[]string{"op", "vault"})
	m.denied = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_denied_total", Help: "Requests denied by space rules or path validation."},
		[]string{"caller", "space", "op", "reason"})
	m.writes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_write_total", Help: "Write operations by result (ok, conflict, error)."},
		[]string{"caller", "op", "result"})
	m.externalCommits = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "obs_srv_external_commits_total", Help: "Commits created for out-of-band edits."})
	m.indexNotes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "obs_srv_index_notes", Help: "Notes in the current index snapshot."},
		[]string{"vault"})
	m.unresolved = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "obs_srv_index_unresolved_links", Help: "Unresolved links per space."},
		[]string{"vault", "space"})
	m.indexLag = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "obs_srv_index_lag_seconds", Help: "Seconds since the last completed scan."},
		[]string{"vault"})
	m.rebuildSeconds = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "obs_srv_index_rebuild_seconds", Help: "Duration of the last full index rebuild."},
		[]string{"vault"})
	m.authFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_auth_failures_total", Help: "Rejected bearer tokens by real reason (unknown, expired, disabled); clients always see the same 401."},
		[]string{"reason"})
	m.catalogChanges = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_catalog_changes_total", Help: "Changes of the catalog (vaults, spaces, users, keys, admin credentials) by operation and result (ok, invalid, not_found, conflict, apply_error, error)."},
		[]string{"op", "result"})
	m.catalogRefresh = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_catalog_refresh_total", Help: "Catalog changes made by another process (a local command) that the server picked up, by result (ok, error)."},
		[]string{"result"})
	m.adminRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_admin_requests_total", Help: "Admin interface requests by operation and result (ok, an error code, unauthorized, rate_limited)."},
		[]string{"op", "result"})
	m.adminAuthFails = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "obs_admin_auth_failures_total", Help: "Rejected credentials on the admin interface."})
	m.gitErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_git_errors_total", Help: "Failed git operations."},
		[]string{"op"})
	m.writePhase = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "obs_srv_write_phase_seconds", Help: "Time spent per write phase (lock_wait, external_precommit, write_files, git_commit, index_refresh, index_scan).",
		Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}},
		[]string{"phase"})
	m.searches = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "obs_srv_search_total", Help: "Successful search-type calls (search, grep, over REST or MCP) by operation, caller and outcome (hit, empty)."},
		[]string{"op", "caller", "outcome"})
	m.reg.MustRegister(m.searches, m.writePhase, m.requests, m.duration, m.denied, m.writes, m.externalCommits,
		m.indexNotes, m.unresolved, m.indexLag, m.rebuildSeconds, m.gitErrors, m.authFailures, m.catalogChanges, m.catalogRefresh, m.adminRequests, m.adminAuthFails,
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
func (m *Metrics) Request(op, caller, vault, code string, seconds float64) {
	if m == nil {
		return
	}
	m.requests.WithLabelValues(op, caller, vault, code).Inc()
	m.duration.WithLabelValues(op, vault).Observe(seconds)
}

// Search counts one successful search-type call as a hit or an empty result.
func (m *Metrics) Search(op, caller string, results int) {
	if m == nil {
		return
	}
	outcome := "hit"
	if results == 0 {
		outcome = "empty"
	}
	m.searches.WithLabelValues(op, caller, outcome).Inc()
}

// Denied records a request rejected by space rules or path validation.
func (m *Metrics) Denied(caller, space, op, reason string) {
	if m == nil {
		return
	}
	m.denied.WithLabelValues(caller, space, op, reason).Inc()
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

// SetIndex updates one vault's index gauges. unresolved maps space name to
// count; the caller passes every space so none is left stale.
func (m *Metrics) SetIndex(vault string, notes int, unresolved map[string]int, lagSeconds float64) {
	if m == nil {
		return
	}
	m.indexNotes.WithLabelValues(vault).Set(float64(notes))
	for z, n := range unresolved {
		m.unresolved.WithLabelValues(vault, z).Set(float64(n))
	}
	m.indexLag.WithLabelValues(vault).Set(lagSeconds)
}

// SetRebuildSeconds records the duration of a vault's last full rebuild.
func (m *Metrics) SetRebuildSeconds(vault string, s float64) {
	if m == nil {
		return
	}
	m.rebuildSeconds.WithLabelValues(vault).Set(s)
}

// DropVault removes a vault's index series (the vault is no longer served).
func (m *Metrics) DropVault(vault string) {
	if m == nil {
		return
	}
	l := prometheus.Labels{"vault": vault}
	m.indexNotes.DeletePartialMatch(l)
	m.unresolved.DeletePartialMatch(l)
	m.indexLag.DeletePartialMatch(l)
	m.rebuildSeconds.DeletePartialMatch(l)
}

// AuthFailure counts one rejected token by its real reason.
func (m *Metrics) AuthFailure(reason string) {
	if m == nil {
		return
	}
	m.authFailures.WithLabelValues(reason).Inc()
}

// CatalogChange counts one change of the catalog.
func (m *Metrics) CatalogChange(op, result string) {
	if m == nil {
		return
	}
	m.catalogChanges.WithLabelValues(op, result).Inc()
}

// CatalogRefresh counts one pick-up of another process's catalog change.
func (m *Metrics) CatalogRefresh(result string) {
	if m == nil {
		return
	}
	m.catalogRefresh.WithLabelValues(result).Inc()
}

// AdminRequest counts one admin interface request.
func (m *Metrics) AdminRequest(op, result string) {
	if m == nil {
		return
	}
	m.adminRequests.WithLabelValues(op, result).Inc()
}

// AdminAuthFailure counts one rejected admin credential.
func (m *Metrics) AdminAuthFailure() {
	if m == nil {
		return
	}
	m.adminAuthFails.Inc()
}

// WritePhase records the duration of one phase of a write.
func (m *Metrics) WritePhase(phase string, seconds float64) {
	if m == nil {
		return
	}
	m.writePhase.WithLabelValues(phase).Observe(seconds)
}
