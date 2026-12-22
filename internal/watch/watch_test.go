package watch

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
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/notify"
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
