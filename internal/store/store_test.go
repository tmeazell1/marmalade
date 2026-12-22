package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/finding"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestFindingLifecycle(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now()
	f := finding.Finding{Scope: "failed:sabnzbd", DedupeKey: "failed:sabnzbd|a", Source: "sabnzbd", Severity: finding.Warning, Title: "Failed"}
	step := func(at time.Time, findings []finding.Finding, completed []string, want ...EventKind) {
		t.Helper()
		if err := s.Apply(ctx, findings, completed, at); err != nil {
			t.Fatal(err)
		}
		events, err := s.Pending(ctx, at, 24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != len(want) || (len(want) > 0 && events[0].Kind != want[0]) {
			t.Fatalf("events = %+v, want %v", events, want)
		}
		if err := s.MarkNotified(ctx, events, at); err != nil {
			t.Fatal(err)
		}
	}
	current, done := []finding.Finding{f}, []string{f.Scope}
	step(now, current, done, New)
	step(now.Add(time.Hour), current, done)
	step(now.Add(25*time.Hour), current, done, Reminder)

	f.Severity = finding.Critical
	step(now.Add(26*time.Hour), []finding.Finding{f}, done, New)

	// An incomplete check cannot resolve a finding.
	step(now.Add(27*time.Hour), nil, nil)
	step(now.Add(28*time.Hour), nil, done, Resolved)
	step(now.Add(29*time.Hour), nil, done)
	step(now.Add(30*time.Hour), current, done, New)
}

func TestUnannouncedFindingResolvesSilently(t *testing.T) {
	s, ctx := open(t), context.Background()
	f := finding.Finding{Scope: "disk", DedupeKey: "disk|/x", Severity: finding.Warning}
	if err := s.Apply(ctx, []finding.Finding{f}, []string{"disk"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, nil, []string{"disk"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if events, err := s.Pending(ctx, time.Now(), time.Hour); err != nil || len(events) != 0 {
		t.Fatalf("events = %v, %v", events, err)
	}
}

func TestProgressTimerAndHistoryRetention(t *testing.T) {
	s, ctx := open(t), context.Background()
	start := time.UnixMilli(time.Now().UnixMilli())
	since := func(value string, at time.Time) time.Time {
		got, err := s.Since(ctx, "k", value, at, 20*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	since("1", start)
	if got := since("1", start.Add(10*time.Minute)); !got.Equal(start) {
		t.Fatalf("unchanged value restarted timer: %v", got)
	}
	if got := since("1", start.Add(time.Hour)); !got.Equal(start.Add(time.Hour)) {
		t.Fatalf("unobserved gap counted as a stall: %v", got)
	}
	if got := since("2", start.Add(65*time.Minute)); !got.Equal(start.Add(65 * time.Minute)) {
		t.Fatalf("progress did not restart timer: %v", got)
	}

	for _, at := range []time.Time{start.AddDate(0, 0, -31), start} {
		if err := s.SaveExchange(ctx, "c", "q", "a", "[]", at); err != nil {
			t.Fatal(err)
		}
	}
	count := func(days int) (n int) {
		if err := s.PurgeHistory(ctx, start.Add(time.Minute), days); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(30); got != 1 {
		t.Fatalf("after 30-day purge: %d", got)
	}
	if got := count(0); got != 0 {
		t.Fatalf("after disabling history: %d", got)
	}
}
