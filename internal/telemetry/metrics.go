// Package telemetry provides opt-in, process-local operational metrics.
package telemetry

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/tools"
)

var severities = []string{"warning", "critical", "other"}
var categories = []string{"reachability", "health", "queue", "stalled", "failed", "indexers", "disk", "other"}

type Metrics struct {
	snapshotMu      sync.RWMutex
	registry        *prometheus.Registry
	runs            *prometheus.CounterVec
	runDuration     *prometheus.HistogramVec
	lastComplete    prometheus.Gauge
	requests        *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
	findings        *prometheus.GaugeVec
	findingsUpdated prometheus.Gauge
	notifications   *prometheus.CounterVec
	toolCalls       *prometheus.CounterVec
	toolDuration    *prometheus.HistogramVec
	modelRequests   *prometheus.CounterVec
	modelDuration   *prometheus.HistogramVec
	modelTokens     *prometheus.CounterVec
	modelCharges    *prometheus.CounterVec
	exportFailed    atomic.Bool
}

func New() *Metrics {
	return newMetrics(true)
}

// NewChat creates metrics for a chat process without watch-only gauges.
func NewChat() *Metrics {
	return newMetrics(false)
}

func newMetrics(watch bool) *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_watch_runs_total", Help: "Completed watch run attempts by outcome.",
		}, []string{"outcome"}),
		runDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "marmalade_watch_run_duration_seconds", Help: "Duration of watch run attempts.",
			Buckets: []float64{0.1, 0.5, 1, 5, 10, 30, 60, 300, 900},
		}, []string{"outcome"}),
		lastComplete: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "marmalade_watch_last_complete_timestamp_seconds", Help: "Unix time of the last fully successful watch run; zero before one completes.",
		}),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_service_request_attempts_total", Help: "Service HTTP request attempts by service and outcome.",
		}, []string{"service", "outcome"}),
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "marmalade_service_request_attempt_duration_seconds", Help: "Duration of service HTTP request attempts.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30},
		}, []string{"service", "outcome"}),
		findings: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "marmalade_watch_active_findings", Help: "Active persisted findings by severity and check category.",
		}, []string{"severity", "category"}),
		findingsUpdated: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "marmalade_watch_findings_snapshot_timestamp_seconds", Help: "Unix time of the last successful findings snapshot; zero before one completes.",
		}),
		notifications: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_notification_deliveries_total", Help: "Notification delivery attempts by destination and outcome.",
		}, []string{"destination", "outcome"}),
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_tool_calls_total", Help: "Executed tool calls by tool and outcome.",
		}, []string{"tool", "outcome"}),
		toolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "marmalade_tool_call_duration_seconds", Help: "Duration of executed tool calls.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60},
		}, []string{"tool", "outcome"}),
		modelRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_model_requests_total", Help: "Model request attempts by outcome, including budget denials.",
		}, []string{"outcome"}),
		modelDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "marmalade_model_request_duration_seconds", Help: "Duration of model request attempts.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30, 60},
		}, []string{"outcome"}),
		modelTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_model_provider_tokens_total", Help: "Provider-reported tokens received by this process, including unsettled usage.",
		}, []string{"direction"}),
		modelCharges: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "marmalade_model_estimated_ledger_charge_usd_total", Help: "Conservative ledger charges settled by this process; not provider billing.",
		}, []string{"outcome"}),
	}
	m.registry.MustRegister(m.requests, m.requestDuration, m.toolCalls, m.toolDuration, m.modelRequests, m.modelDuration, m.modelTokens, m.modelCharges)
	if watch {
		m.registry.MustRegister(m.runs, m.runDuration, m.lastComplete, m.findings, m.findingsUpdated, m.notifications)
	}
	return m
}

func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		m.snapshotMu.RLock()
		families, err := m.registry.Gather()
		m.snapshotMu.RUnlock()
		if err != nil {
			m.exportFailed.Store(true)
			http.Error(w, "could not gather metrics", http.StatusInternalServerError)
			return
		}
		var body bytes.Buffer
		for _, family := range families {
			if _, err := expfmt.MetricFamilyToText(&body, family); err != nil {
				m.exportFailed.Store(true)
				http.Error(w, "could not encode metrics", http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		n, err := w.Write(body.Bytes())
		m.exportFailed.Store(err != nil || n != body.Len())
	})
}

// ExportError reports the most recent metrics export failure, if any.
func (m *Metrics) ExportError() error {
	if m.exportFailed.Load() {
		return errors.New("metrics export failed")
	}
	return nil
}

func (m *Metrics) ObserveService(service, outcome string, duration time.Duration) {
	switch service {
	case "Sonarr", "Radarr", "Prowlarr", "Jellyfin", "SABnzbd", "qBittorrent", "ntfy":
		service = strings.ToLower(service)
	default:
		service = "other"
	}
	switch outcome {
	case "success", "failed", "timeout", "http_error", "read_error", "oversized":
	default:
		outcome = "other"
	}
	m.requests.WithLabelValues(service, outcome).Inc()
	m.requestDuration.WithLabelValues(service, outcome).Observe(duration.Seconds())
}

func (m *Metrics) ObserveRun(outcome string, duration time.Duration, finished time.Time) {
	switch outcome {
	case "complete", "partial", "unsupported", "timeout", "failed":
	default:
		outcome = "failed"
	}
	m.runs.WithLabelValues(outcome).Inc()
	m.runDuration.WithLabelValues(outcome).Observe(duration.Seconds())
	if outcome == "complete" {
		m.lastComplete.Set(float64(finished.Unix()))
	}
}

func (m *Metrics) ObserveNotification(destination string, succeeded bool) {
	switch destination {
	case "console", "ntfy":
	default:
		destination = "other"
	}
	outcome := "failed"
	if succeeded {
		outcome = "success"
	}
	m.notifications.WithLabelValues(destination, outcome).Inc()
}

func (m *Metrics) ObserveTool(name, outcome string, duration time.Duration) {
	name = tools.TelemetryName(name)
	switch outcome {
	case "completed", "partial", "unsupported", "timeout", "failed":
	default:
		outcome = "failed"
	}
	m.toolCalls.WithLabelValues(name, outcome).Inc()
	m.toolDuration.WithLabelValues(name, outcome).Observe(duration.Seconds())
}

func (m *Metrics) ObserveModel(outcome string, duration time.Duration, input, output int, hasUsage bool) {
	switch outcome {
	case "success", "invalid_request", "budget_denied", "request_failed", "http_error", "invalid_response", "settlement_failed":
	default:
		outcome = "other"
	}
	m.modelRequests.WithLabelValues(outcome).Inc()
	m.modelDuration.WithLabelValues(outcome).Observe(duration.Seconds())
	if hasUsage && input > 0 && output >= 0 {
		m.modelTokens.WithLabelValues("input").Add(float64(input))
		m.modelTokens.WithLabelValues("output").Add(float64(output))
	}
}

func (m *Metrics) ObserveCharge(outcome string, usd float64) {
	if outcome != "provider_usage" && outcome != "exceeded" {
		return
	}
	if usd >= 0 {
		m.modelCharges.WithLabelValues(outcome).Add(usd)
	}
}

func (m *Metrics) SetFindings(counts []store.FindingCount, observedAt time.Time) {
	totals := make(map[[2]string]int64)
	for _, count := range counts {
		severity := string(count.Severity)
		if severity != "warning" && severity != "critical" {
			severity = "other"
		}
		category, _, _ := strings.Cut(count.Scope, ":")
		switch category {
		case "reachability", "health", "queue", "stalled", "failed", "indexers", "disk":
		default:
			category = "other"
		}
		totals[[2]string{severity, category}] += count.Count
	}
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	for _, severity := range severities {
		for _, category := range categories {
			m.findings.WithLabelValues(severity, category).Set(float64(totals[[2]string{severity, category}]))
		}
		m.findingsUpdated.Set(float64(observedAt.Unix()))
	}
}
