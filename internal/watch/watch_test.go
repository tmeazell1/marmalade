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

func TestHealthReportsIncompleteChecksAndNotificationFailures(t *testing.T) {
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

	// An outage leaves other checks incomplete, so the run is degraded.
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("incomplete run should return an error")
	}
	code, health := body()
	if code != http.StatusServiceUnavailable || health["last_run_status"] != "partial" || health["last_run_id"] == "" {
		t.Fatalf("incomplete run reported healthy: %d %v", code, health)
	}
	if strings.Contains(rec(t, runner), "unreachable") {
		t.Fatal("health leaked finding details")
	}

	// No completed check means the monitor cannot see anything.
	result = monitors.Result{Failures: []monitors.Failure{{Check: "reachability:sonarr", Status: obs.Timeout}}}
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("timed-out checks should return an error")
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

func TestHealthReportsPersistenceFailureAfterSuccessfulRun(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	runner := &Runner{
		Check: func(context.Context, time.Time) monitors.Result {
			return monitors.Result{Completed: []string{"disk"}}
		},
		Store: state, Log: io.Discard, Interval: time.Minute,
		Redact: func(s string) string { return s },
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("expected persistence failure")
	}
	w := httptest.NewRecorder()
	runner.Health(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "run_failed") {
		t.Fatalf("persistence failure reported healthy: %d %s", w.Code, w.Body.String())
	}
}

func TestRunOnceDoesNotPersistTimedOutCheck(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	now := time.Now()
	f := finding.Finding{Scope: "disk", DedupeKey: "disk|fixture", Severity: finding.Warning}
	if err := state.Apply(context.Background(), []finding.Finding{f}, []string{"disk"}, now); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{
		Check: func(ctx context.Context, _ time.Time) monitors.Result {
			<-ctx.Done()
			return monitors.Result{Completed: []string{"disk"}}
		},
		Store: state, Log: io.Discard, Interval: time.Millisecond,
		Redact: func(s string) string { return s },
	}
	if err := runner.RunOnce(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
	events, err := state.Pending(context.Background(), now, time.Hour)
	if err != nil || len(events) != 1 || events[0].Finding.DedupeKey != f.DedupeKey {
		t.Fatalf("timed-out check changed finding state: %+v, %v", events, err)
	}
	w := httptest.NewRecorder()
	runner.Health(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("timed-out run reported healthy: %d %s", w.Code, w.Body.String())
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
