package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/notify"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/store"
)

type recorder struct {
	fail   bool
	events []store.Event
}

func (r *recorder) Notify(_ context.Context, events []store.Event) error {
	if r.fail {
		return errors.New("delivery failed")
	}
	r.events = append(r.events, events...)
	return nil
}

func TestHealthSeparatesMonitorFailuresFromServiceOutages(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	result := monitors.Result{
		Findings:  []finding.Finding{{Scope: "reachability:sonarr", DedupeKey: "reachability:sonarr|unreachable", Severity: finding.Critical}},
		Completed: []string{"reachability:sonarr"},
		Failures:  []monitors.Failure{{Check: "reachability:sonarr", Status: obs.Failed}},
	}
	sink := &recorder{}
	runner := &Runner{
		Check: func(context.Context, time.Time) monitors.Result { return result },
		Store: state, Notifiers: []notify.Notifier{sink}, Log: io.Discard, Interval: time.Minute,
		Redact: func(s string) string { return s },
	}
	body := func() (int, map[string]any) {
		rec := httptest.NewRecorder()
		runner.Health(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var decoded map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		return rec.Code, decoded
	}

	// A detected outage is a finding; the monitor itself is working.
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	code, health := body()
	if code != http.StatusOK || health["last_run_status"] != "partial" || health["last_run_id"] == "" {
		t.Fatalf("outage should not fail health: %d %v", code, health)
	}
	if strings.Contains(rec(t, runner), "unreachable") {
		t.Fatal("health leaked finding details")
	}

	// No completed check means the monitor cannot see anything.
	result = monitors.Result{Failures: []monitors.Failure{{Check: "reachability:sonarr", Status: obs.Timeout}}}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if code, health := body(); code != http.StatusServiceUnavailable || health["status"] != "degraded" || health["last_run_status"] != "timeout" {
		t.Fatalf("blind monitor reported healthy: %d %v", code, health)
	}

	// Failing alert delivery is surfaced until it recovers.
	result = monitors.Result{
		Findings:  []finding.Finding{{Scope: "disk", DedupeKey: "disk|/x", Severity: finding.Warning}},
		Completed: []string{"disk"},
	}
	sink.fail = true
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("delivery failure was hidden")
	}
	if code, health := body(); code != http.StatusServiceUnavailable || fmt.Sprint(health["problems"]) != "[notification_failing]" {
		t.Fatalf("failing notifications reported healthy: %d %v", code, health)
	}
	sink.fail = false
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if code, _ := body(); code != http.StatusOK {
		t.Fatalf("health did not recover: %d", code)
	}
}

func rec(t *testing.T, runner *Runner) string {
	t.Helper()
	w := httptest.NewRecorder()
	runner.Health(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	return w.Body.String()
}

func TestFailedDeliveryRetriesAndHealthReportsRuns(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	sink := &recorder{fail: true}
	runner := &Runner{
		Check: func(context.Context, time.Time) monitors.Result {
			return monitors.Result{
				Findings:  []finding.Finding{{Scope: "disk", DedupeKey: "disk|/x", Severity: finding.Warning, Title: "Low token-value"}},
				Completed: []string{"disk"},
			}
		},
		Store: state, Notifiers: []notify.Notifier{sink}, Log: io.Discard, Interval: time.Minute,
		Redact: func(s string) string { return strings.ReplaceAll(s, "token-value", "[REDACTED]") },
	}
	health := func() int {
		rec := httptest.NewRecorder()
		runner.Health(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return rec.Code
	}
	if health() != http.StatusServiceUnavailable {
		t.Fatal("healthy before the first run")
	}
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("delivery failure was hidden")
	}
	sink.fail = false
	for range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.events) != 1 || sink.events[0].Kind != store.New || strings.Contains(sink.events[0].Finding.Title, "token-value") {
		t.Fatalf("events = %+v", sink.events)
	}
	if health() != http.StatusOK {
		t.Fatal("unhealthy after a run")
	}
}
