package telemetry_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/notify"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/telemetry"
	"github.com/tmeazell1/marmalade/internal/watch"
)

type notifier struct{ fail bool }

type failedScrapeWriter struct {
	header http.Header
	short  bool
}

func (w *failedScrapeWriter) Header() http.Header { return w.header }
func (*failedScrapeWriter) WriteHeader(int)       {}
func (w *failedScrapeWriter) Write(data []byte) (int, error) {
	if w.short {
		return len(data) - 1, nil
	}
	return 0, errors.New("private-path fake-secret")
}

func (n *notifier) Notify(context.Context, []store.Event) error {
	if n.fail {
		return errors.New("private-secret")
	}
	return nil
}

func TestMetricsExportFailureDegradesWatchHealthUntilRecovery(t *testing.T) {
	metrics := telemetry.New()
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	runner := &watch.Runner{
		Check: func(context.Context, time.Time) monitors.Result { return monitors.Result{Completed: []string{"disk"}} },
		Store: state, Log: io.Discard, Interval: time.Minute, Redact: func(s string) string { return s },
		Metrics: metrics, TelemetryError: metrics.ExportError,
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, short := range []bool{false, true} {
		metrics.Handler().ServeHTTP(&failedScrapeWriter{header: make(http.Header), short: short}, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if err := metrics.ExportError(); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("export failure not safely surfaced: %v", err)
		}
		health := httptest.NewRecorder()
		runner.Health(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if health.Code != http.StatusServiceUnavailable || !strings.Contains(health.Body.String(), "telemetry_failing") {
			t.Fatalf("failed metrics export reported healthy: %d %s", health.Code, health.Body.String())
		}
		scrape := httptest.NewRecorder()
		metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		health = httptest.NewRecorder()
		runner.Health(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if scrape.Code != http.StatusOK || metrics.ExportError() != nil || health.Code != http.StatusOK {
			t.Fatal("successful metrics export did not restore health")
		}
	}
}

func TestAllMetricLabelInputsAreBounded(t *testing.T) {
	const private = "private-title-fake-secret"
	metrics := telemetry.New()
	now := time.Now()
	metrics.ObserveRun(private, time.Second, now)
	metrics.ObserveService(private, private, time.Second)
	metrics.ObserveNotification(private, false)
	metrics.ObserveTool(private, private, time.Second)
	metrics.ObserveModel(private, time.Second, 1, 1, true)
	metrics.ObserveCharge(private, 1)
	metrics.SetFindings([]store.FindingCount{{Severity: finding.Severity(private), Scope: private + ":/private-path", Count: 1}}, now)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics scrape failed: %d", rec.Code)
	}
	output := rec.Body.String()
	if strings.Contains(output, private) || strings.Contains(output, "/private-path") {
		t.Fatal("metrics leaked an untrusted label")
	}
	for _, want := range []string{
		`marmalade_watch_runs_total{outcome="failed"} 1`,
		`marmalade_service_request_attempts_total{outcome="other",service="other"} 1`,
		`marmalade_notification_deliveries_total{destination="other",outcome="failed"} 1`,
		`marmalade_tool_calls_total{outcome="failed",tool="other"} 1`,
		`marmalade_model_requests_total{outcome="other"} 1`,
		`marmalade_watch_active_findings{category="other",severity="other"} 1`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("missing bounded metric %q", want)
		}
	}
	if strings.Contains(output, "marmalade_model_estimated_ledger_charge_usd_total") {
		t.Fatal("unknown charge outcome was recorded")
	}
}

func TestDashboardReferencesExportedMetrics(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "marmalade-dashboard.json"))
	if err != nil {
		t.Fatal(err)
	}
	var dashboard struct {
		Panels []struct {
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(raw, &dashboard); err != nil {
		t.Fatal(err)
	}
	metrics := telemetry.New()
	now := time.Now()
	metrics.ObserveRun("complete", time.Second, now)
	metrics.ObserveService("Sonarr", "success", time.Second)
	metrics.ObserveNotification("console", true)
	metrics.ObserveTool("get_service_health", "completed", time.Second)
	metrics.ObserveModel("success", time.Second, 1, 1, true)
	metrics.ObserveCharge("provider_usage", 0.01)
	metrics.SetFindings(nil, now)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics scrape failed: %d", rec.Code)
	}
	families, err := new(expfmt.TextParser).TextToMetricFamilies(strings.NewReader(rec.Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	known := make(map[string]bool)
	for name, family := range families {
		known[name] = true
		if family.GetType() == dto.MetricType_HISTOGRAM {
			known[name+"_bucket"] = true
		}
	}
	metricPattern := regexp.MustCompile(`\bmarmalade_[a-z0-9_]+\b`)
	queries := 0
	for _, panel := range dashboard.Panels {
		for _, target := range panel.Targets {
			queries++
			names := metricPattern.FindAllString(target.Expr, -1)
			if len(names) == 0 {
				t.Error("dashboard query has no Marmalade metric")
			}
			for _, name := range names {
				if !known[name] {
					t.Errorf("dashboard references unexported metric %s", name)
				}
			}
		}
	}
	if queries == 0 {
		t.Fatal("dashboard has no metric queries")
	}
}

func TestWatchMetricsAreBoundedAndReflectPersistedState(t *testing.T) {
	metrics := telemetry.New()
	before := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(before, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if strings.Contains(before.Body.String(), "marmalade_watch_active_findings") || !strings.Contains(before.Body.String(), "marmalade_watch_findings_snapshot_timestamp_seconds 0") {
		t.Fatal("metrics presented an uninitialized finding snapshot as empty")
	}
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()

	first := finding.Finding{Scope: "disk:private-path", DedupeKey: "disk|private-secret", Severity: finding.Warning, Title: "private-title"}
	result := monitors.Result{Findings: []finding.Finding{first}, Completed: []string{first.Scope}}
	sink := &notifier{}
	runner := &watch.Runner{
		Check: func(context.Context, time.Time) monitors.Result { return result },
		Store: state, Notifiers: []notify.Notifier{sink}, Redact: func(s string) string { return s },
		Log: io.Discard, Interval: time.Minute, Metrics: metrics,
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	result = monitors.Result{
		Completed: []string{"health:sonarr"},
		Failures:  []monitors.Failure{{Check: "disk:private-path", Status: obs.Timeout}},
	}
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("partial run should fail")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "private-secret")
	}))
	defer server.Close()
	client := httpclient.New(nil)
	client.Retries = 0
	client.Metrics = metrics
	req, err := httpclient.NewRequest(context.Background(), http.MethodGet, server.URL+"/private-path?key=private-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req, "Sonarr"); err == nil {
		t.Fatal("expected service error")
	}
	metrics.ObserveService("private-title", "private-secret", time.Second)
	metrics.ObserveNotification("private-path", false)

	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape failed: %d %s", rec.Code, body)
	}
	for _, private := range []string{"private-secret", "private-path", "private-title", server.URL} {
		if strings.Contains(body, private) {
			t.Fatalf("metrics leaked %q", private)
		}
	}
	for _, want := range []string{
		`marmalade_watch_runs_total{outcome="complete"} 1`,
		`marmalade_watch_runs_total{outcome="partial"} 1`,
		`marmalade_watch_active_findings{category="disk",severity="warning"} 1`,
		`marmalade_service_request_attempts_total{outcome="http_error",service="sonarr"} 1`,
		`marmalade_service_request_attempts_total{outcome="other",service="other"} 1`,
		`marmalade_notification_deliveries_total{destination="other",outcome="success"} 1`,
		`marmalade_notification_deliveries_total{destination="other",outcome="failed"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing metric %q", want)
		}
	}
}
