// Package watch runs monitors on a schedule and delivers new findings.
package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/monitors"
	"github.com/tmeazell1/marmalade/internal/notify"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/store"
)

const remindAfter = 24 * time.Hour

type Runner struct {
	// Check runs the monitors with the given run start time.
	Check     func(context.Context, time.Time) monitors.Result
	Store     *store.Store
	Notifiers []notify.Notifier
	Redact    func(string) string
	Log       io.Writer
	Interval  time.Duration

	mu           sync.Mutex
	lastRun      time.Time
	lastErrors   int
	lastStatus   obs.Status
	lastRunID    string
	notifyFailed bool
}

// RunOnce checks every monitor, saves state, and notifies about changes.
func (r *Runner) RunOnce(ctx context.Context) error {
	ctx, runID := obs.Ensure(ctx, obs.Run)
	started := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, r.Interval)
	defer cancel()
	result := r.Check(runCtx, started)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	finding.Redact(result.Findings, r.Redact)
	for i := range result.Errors {
		result.Errors[i] = r.Redact(result.Errors[i])
		if _, err := fmt.Fprintf(r.Log, "Check failed (run %s): %s\n", runID, result.Errors[i]); err != nil {
			return err
		}
	}
	status := result.Status()
	if err := r.Store.Apply(ctx, result.Findings, result.Completed, started); err != nil {
		return err
	}
	if err := r.Store.RecordRun(ctx, runID, started, time.Now(), len(result.Findings), status, result.Errors); err != nil {
		return err
	}
	r.mu.Lock()
	r.lastRun, r.lastErrors, r.lastStatus, r.lastRunID = time.Now(), len(result.Errors), status, runID
	r.mu.Unlock()

	events, err := r.Store.Pending(ctx, started, remindAfter)
	if err != nil || len(events) == 0 {
		return err
	}
	var failures []error
	for _, n := range r.Notifiers {
		if err := n.Notify(ctx, events); err != nil {
			failures = append(failures, err)
		}
	}
	r.mu.Lock()
	r.notifyFailed = len(failures) > 0
	r.mu.Unlock()
	if len(failures) > 0 {
		// Leave events pending so they are retried on the next run.
		return errors.Join(failures...)
	}
	return r.Store.MarkNotified(ctx, events, started)
}

// Loop runs immediately, then every Interval until the context is cancelled.
func (r *Runner) Loop(ctx context.Context) error {
	ticker := time.NewTicker(r.Interval)
	defer ticker.Stop()
	for {
		if err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
			if _, writeErr := fmt.Fprintln(r.Log, "Watch run failed:", r.Redact(err.Error())); writeErr != nil {
				return writeErr
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Health reports whether the monitor itself is working. It returns 200 only when
// a run finished recently, at least one check completed, and alert delivery is
// not failing. A service outage found by the monitor is a finding, not a health
// failure. It never includes finding details.
func (r *Runner) Health(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != "/healthz" {
		http.NotFound(w, req)
		return
	}
	r.mu.Lock()
	last, checkErrors, lastStatus, runID, notifyFailed := r.lastRun, r.lastErrors, r.lastStatus, r.lastRunID, r.notifyFailed
	r.mu.Unlock()
	status, code := "ok", http.StatusOK
	problems := []string{}
	switch {
	case last.IsZero():
		status, code = "starting", http.StatusServiceUnavailable
	case time.Since(last) > 2*r.Interval:
		status, code = "stale", http.StatusServiceUnavailable
	default:
		if lastStatus != obs.Complete && lastStatus != obs.Partial {
			problems = append(problems, "no_checks_completed")
		}
		if notifyFailed {
			problems = append(problems, "notification_failing")
		}
		if len(problems) > 0 {
			status, code = "degraded", http.StatusServiceUnavailable
		}
	}
	body := map[string]any{"status": status, "check_errors": checkErrors, "problems": problems}
	if !last.IsZero() {
		body["last_run"] = last.UTC().Format(time.RFC3339)
		body["last_run_status"] = lastStatus
		body["last_run_id"] = runID
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
