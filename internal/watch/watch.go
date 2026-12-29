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
	"github.com/tmeazell1/marmalade/internal/tracing"
)

const remindAfter = 24 * time.Hour

var errLogOutput = errors.New("watch log output failed")

type Runner struct {
	// Check runs the monitors with the given run start time.
	Check          func(context.Context, time.Time) monitors.Result
	Store          *store.Store
	Notifiers      []notify.Notifier
	Redact         func(string) string
	Log            io.Writer
	Interval       time.Duration
	TelemetryError func() error
	Metrics        interface {
		ObserveRun(outcome string, duration time.Duration, finished time.Time)
		ObserveNotification(destination string, succeeded bool)
		SetFindings(counts []store.FindingCount, observedAt time.Time)
	}

	mu           sync.Mutex
	lastRun      time.Time
	lastErrors   int
	lastStatus   obs.Status
	lastRunID    string
	notifyFailed bool
	runFailed    bool
}

// RunOnce checks every monitor, saves state, and notifies about changes.
func (r *Runner) RunOnce(ctx context.Context) (runErr error) {
	started := time.Now()
	outcome := string(obs.Failed)
	stage := "initialization"
	runID := ""
	findings, incomplete := 0, 0
	ctx, span := tracing.Start(ctx, tracing.Run)
	defer func() {
		tracing.Finish(span, outcome)
		if err := tracing.Error(ctx); err != nil {
			runErr, outcome = err, string(obs.Failed)
		}
		if err := writeLog(r.Log, map[string]any{
			"event": "watch_run", "run_id": runID, "outcome": outcome, "stage": stage,
			"findings": findings, "incomplete_reports": incomplete, "duration_ms": time.Since(started).Milliseconds(),
		}); err != nil {
			runErr, outcome = errors.Join(runErr, err), string(obs.Failed)
		}
		if r.Metrics != nil {
			finished := time.Now()
			r.Metrics.ObserveRun(outcome, finished.Sub(started), finished)
		}
		r.mu.Lock()
		r.runFailed = runErr != nil
		if runErr == nil {
			r.notifyFailed = false
		}
		r.mu.Unlock()
	}()
	if err := tracing.Error(ctx); err != nil {
		return err
	}
	var err error
	ctx, runID, err = obs.Ensure(ctx, obs.Run)
	if err != nil {
		return err
	}
	if !obs.ValidID(runID) {
		return fmt.Errorf("invalid run correlation ID")
	}
	tracing.Set(span, "run_id", runID)
	stage = "checks"
	runCtx, cancel := context.WithTimeout(ctx, r.Interval)
	defer cancel()
	result := r.Check(runCtx, started)
	if err := tracing.Error(ctx); err != nil {
		return err
	}
	if runCtx.Err() != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			outcome = string(obs.Timeout)
		}
		return runCtx.Err()
	}
	finding.Redact(result.Findings, r.Redact)
	findings, incomplete = len(result.Findings), len(result.Errors)
	for i := range result.Errors {
		result.Errors[i] = r.Redact(result.Errors[i])
	}
	status := result.Status()
	stage = "persist_findings"
	if err := r.Store.Apply(ctx, result.Findings, result.Completed, started); err != nil {
		return err
	}
	if r.Metrics != nil {
		stage = "findings_snapshot"
		counts, err := r.Store.ActiveCounts(ctx)
		if err != nil {
			return err
		}
		r.Metrics.SetFindings(counts, time.Now())
	}
	stage = "record_run"
	if err := r.Store.RecordRun(ctx, runID, started, time.Now(), len(result.Findings), status, result.Errors); err != nil {
		return err
	}
	r.mu.Lock()
	r.lastRun, r.lastErrors, r.lastStatus, r.lastRunID = time.Now(), len(result.Errors), status, runID
	r.mu.Unlock()

	stage = "pending_notifications"
	events, err := r.Store.Pending(ctx, started, remindAfter)
	if err != nil {
		return err
	}
	if len(events) > 0 {
		var failures []error
		for _, n := range r.Notifiers {
			stage = "notification"
			err := n.Notify(ctx, events)
			destination := "other"
			switch n.(type) {
			case notify.Console:
				destination = "console"
			case *notify.Ntfy:
				destination = "ntfy"
			}
			if r.Metrics != nil {
				r.Metrics.ObserveNotification(destination, err == nil)
			}
			delivery := "success"
			if err != nil {
				delivery = "failed"
			}
			if logErr := writeLog(r.Log, map[string]any{"event": "notification_delivery", "run_id": runID, "destination": destination, "outcome": delivery}); logErr != nil {
				return logErr
			}
			if err != nil {
				failures = append(failures, err)
			}
		}
		if len(failures) > 0 {
			r.mu.Lock()
			r.notifyFailed = true
			r.mu.Unlock()
			// Leave events pending so they are retried on the next run.
			return errors.Join(failures...)
		}
		stage = "mark_notified"
		if err := r.Store.MarkNotified(ctx, events, started); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.notifyFailed = false
	r.mu.Unlock()
	stage = "finished"
	if status != obs.Complete {
		outcome = string(status)
		return fmt.Errorf("monitor checks incomplete (%s)", status)
	}
	outcome = string(obs.Complete)
	return nil
}

func writeLog(w io.Writer, event map[string]any) error {
	if w == nil {
		return errLogOutput
	}
	data, err := json.Marshal(event)
	if err != nil {
		return errLogOutput
	}
	data = append(data, '\n')
	if n, err := w.Write(data); err != nil || n != len(data) {
		return errLogOutput
	}
	return nil
}

// Loop runs immediately, then every Interval until the context is cancelled.
func (r *Runner) Loop(ctx context.Context) error {
	ticker := time.NewTicker(r.Interval)
	defer ticker.Stop()
	for {
		if err := r.RunOnce(ctx); errors.Is(err, errLogOutput) {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Health reports whether the monitor itself is working. It returns 200 only when
// the most recent run completed all checks and persistence and alert delivery
// succeeded. It never includes finding details.
func (r *Runner) Health(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != "/healthz" {
		http.NotFound(w, req)
		return
	}
	r.mu.Lock()
	last, checkErrors, lastStatus, runID, notifyFailed, runFailed := r.lastRun, r.lastErrors, r.lastStatus, r.lastRunID, r.notifyFailed, r.runFailed
	r.mu.Unlock()
	status, code := "ok", http.StatusOK
	problems := []string{}
	switch {
	case last.IsZero():
		status, code = "starting", http.StatusServiceUnavailable
	case time.Since(last) > 2*r.Interval:
		status, code = "stale", http.StatusServiceUnavailable
	default:
		if lastStatus != obs.Complete {
			problems = append(problems, "incomplete_checks")
		}
		if notifyFailed {
			problems = append(problems, "notification_failing")
		}
		if runFailed && !notifyFailed {
			problems = append(problems, "run_failed")
		}
		if r.TelemetryError != nil && r.TelemetryError() != nil {
			problems = append(problems, "telemetry_failing")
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
