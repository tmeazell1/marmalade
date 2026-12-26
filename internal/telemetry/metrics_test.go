package telemetry_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func (n *notifier) Notify(context.Context, []store.Event) error {
	if n.fail {
		return errors.New("private-secret")
	}
	return nil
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
