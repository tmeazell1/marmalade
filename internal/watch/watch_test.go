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
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/notify"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/tracing"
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

func TestRunSpanUsesPersistedRunID(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	runner := &Runner{
		Check: func(context.Context, time.Time) monitors.Result { return monitors.Result{Completed: []string{"disk"}} },
		Store: state, Log: io.Discard, Interval: time.Minute, Redact: func(s string) string { return s },
	}
	var spans strings.Builder
	trace := tracing.New(&spans)
	if err := runner.RunOnce(tracing.With(context.Background(), trace)); err != nil {
		t.Fatal(err)
	}
	if err := trace.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	var event struct {
		Attributes map[string]string `json:"attributes"`
	}
	if err := json.Unmarshal([]byte(spans.String()), &event); err != nil {
		t.Fatal(err)
	}
	if id := event.Attributes["run_id"]; !obs.ValidID(id) || id != runner.lastRunID {
		t.Fatal("run span does not match persisted run ID")
	}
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

type privateFailureNotifier struct{}

func TestInvalidNotificationMetadataDegradesHealthAndRetries(t *testing.T) {
	requests := make(chan struct{}, 2)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := httpclient.New(nil)
	client.HTTP = server.Client()
	notifier, err := notify.NewNtfy(server.URL+"/fixture", client)
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	item := finding.Finding{Scope: "disk", DedupeKey: "disk|fixture", Source: "private-title-fake-secret", Severity: finding.Warning}
	var logs strings.Builder
	runner := &Runner{
		Check: func(context.Context, time.Time) monitors.Result {
			return monitors.Result{Findings: []finding.Finding{item}, Completed: []string{"disk"}}
		},
		Store: state, Notifiers: []notify.Notifier{notifier}, Log: &logs, Interval: time.Minute,
		Redact: func(s string) string { return s },
	}
	if err := runner.RunOnce(context.Background()); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("invalid notification metadata did not fail safely")
	}
	health := httptest.NewRecorder()
	runner.Health(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusServiceUnavailable || !strings.Contains(health.Body.String(), "notification_failing") {
		t.Fatal("notification failure did not degrade health")
	}
	select {
	case <-requests:
		t.Fatal("invalid metadata was sent")
	default:
	}
	item.Source = "sonarr"
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("corrected notification failed: %v", err)
	}
	select {
	case <-requests:
	default:
		t.Fatal("pending notification was not retried")
	}
	health = httptest.NewRecorder()
	runner.Health(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK || strings.Contains(logs.String(), "private-title-fake-secret") {
		t.Fatal("health did not recover or logs leaked private metadata")
	}
}

func (privateFailureNotifier) Notify(context.Context, []store.Event) error {
	return errors.New("private-title fake-secret /private-path")
}

type failingLog struct{}

func (failingLog) Write([]byte) (int, error) { return 0, errors.New("private disk path") }

type shortLog struct{}

func (shortLog) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestWatchLogsAreStructuredAndPrivate(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	var logs strings.Builder
	runner := &Runner{
		Check: func(context.Context, time.Time) monitors.Result {
			return monitors.Result{
				Findings:  []finding.Finding{{Scope: "disk", DedupeKey: "disk|private-title", Title: "private-title", Severity: finding.Warning}},
				Completed: []string{"disk"},
				Failures:  []monitors.Failure{{Check: "private-path", Status: obs.Failed}},
				Errors:    []string{"private-title fake-secret /private-path"},
			}
		},
		Store: state, Notifiers: []notify.Notifier{privateFailureNotifier{}}, Log: &logs,
		Interval: time.Minute, Redact: func(s string) string { return s },
	}
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("notification failure was hidden")
	}
	for _, private := range []string{"private-title", "fake-secret", "/private-path"} {
		if strings.Contains(logs.String(), private) {
			t.Fatalf("watch log leaked %q", private)
		}
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected delivery and run events, got %d", len(lines))
	}
	for _, line := range lines {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["run_id"] != runner.lastRunID || event["outcome"] != "failed" {
			t.Fatalf("unexpected event: %v", event)
		}
		if event["event"] == "watch_run" && (event["findings"] != float64(1) || event["incomplete_reports"] != float64(1) || event["stage"] != "notification") {
			t.Fatalf("missing run counts or failure stage: %v", event)
		}
	}
}

func TestWatchLogFailureDegradesHealth(t *testing.T) {
	state, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	for _, writer := range []io.Writer{failingLog{}, shortLog{}} {
		runner := &Runner{
			Check: func(context.Context, time.Time) monitors.Result { return monitors.Result{Completed: []string{"disk"}} },
			Store: state, Log: writer, Interval: time.Minute, Redact: func(s string) string { return s },
		}
		if err := runner.RunOnce(context.Background()); !errors.Is(err, errLogOutput) || strings.Contains(err.Error(), "private") {
			t.Fatalf("log failure was not safely reported: %v", err)
		}
		w := httptest.NewRecorder()
		runner.Health(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("log failure reported healthy: %d", w.Code)
		}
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
