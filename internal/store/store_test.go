package store

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/obs"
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

func TestDiskFullRollsBackFindingUpdates(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now()
	existing := finding.Finding{Scope: "disk", DedupeKey: "disk|existing", Severity: finding.Warning}
	if err := s.Apply(ctx, []finding.Finding{existing}, []string{"disk"}, now); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := s.db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)); err != nil {
		t.Fatal(err)
	}
	added := []finding.Finding{
		{Scope: "disk", DedupeKey: "disk|new", Severity: finding.Warning},
		{Scope: "disk", DedupeKey: "disk|large", Severity: finding.Warning, Detail: strings.Repeat("x", 1<<20)},
	}
	if err := s.Apply(ctx, added, []string{"disk"}, now.Add(time.Second)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "full") {
		t.Fatalf("expected a full database error, got %v", err)
	}
	events, err := s.Pending(ctx, now, time.Hour)
	if err != nil || len(events) != 1 || events[0].Finding.DedupeKey != existing.DedupeKey {
		t.Fatalf("failed transaction changed findings: %+v %v", events, err)
	}
}

func TestConcurrentWatcherAndHistoryWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	watcher, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()
	chat, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = chat.Close() }()
	start := make(chan struct{})
	failures := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 20; i++ {
			f := finding.Finding{Scope: "disk", DedupeKey: fmt.Sprintf("disk|%d", i), Severity: finding.Warning}
			if err := watcher.Apply(context.Background(), []finding.Finding{f}, nil, time.Now()); err != nil {
				failures <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 20; i++ {
			if err := chat.SaveExchange(context.Background(), "fixture", "question", "answer", "[]", time.Now()); err != nil {
				failures <- err
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	var findings, exchanges int
	if err := watcher.db.QueryRow(`SELECT COUNT(*) FROM findings`).Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if err := watcher.db.QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&exchanges); err != nil {
		t.Fatal(err)
	}
	if findings != 20 || exchanges != 20 {
		t.Fatalf("concurrent writes lost data: findings=%d exchanges=%d", findings, exchanges)
	}
}

func TestConcurrentIndependentProcessWrites(t *testing.T) {
	const marker = "marmalade-chat-helper"
	args := os.Args
	if len(args) >= 2 && args[len(args)-2] == marker {
		chat, err := Open(args[len(args)-1])
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = chat.Close() }()
		if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
			t.Fatal(err)
		}
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 20; i++ {
			if err := chat.SaveExchange(context.Background(), "fixture", "question", "answer", "[]", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := chat.SaveFamilyExchange(context.Background(), "bob", "bob-chat", "question", "answer", "[]", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return
	}

	path := filepath.Join(t.TempDir(), "state.sqlite")
	watcher, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConcurrentIndependentProcessWrites$", "--", marker, path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "ready" {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("child did not start: %q %v %s", line, err, stderr.String())
	}
	if _, err := fmt.Fprintln(stdin, "start"); err != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	_ = stdin.Close()
	for i := 0; i < 20; i++ {
		f := finding.Finding{Scope: "disk", DedupeKey: fmt.Sprintf("disk|%d", i), Severity: finding.Warning}
		if err := watcher.Apply(ctx, []finding.Finding{f}, nil, time.Now()); err != nil {
			cancel()
			_ = cmd.Wait()
			t.Fatal(err)
		}
		if err := watcher.SaveFamilyExchange(ctx, "alice", "alice-chat", "question", "answer", "[]", time.Now()); err != nil {
			cancel()
			_ = cmd.Wait()
			t.Fatal(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child failed: %v %s", err, stderr.String())
	}
	var findings, exchanges, alice, bob int
	if err := watcher.db.QueryRow(`SELECT COUNT(*) FROM findings`).Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if err := watcher.db.QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&exchanges); err != nil {
		t.Fatal(err)
	}
	if err := watcher.db.QueryRow(`SELECT COUNT(*) FROM family_exchanges WHERE user_id='alice'`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	if err := watcher.db.QueryRow(`SELECT COUNT(*) FROM family_exchanges WHERE user_id='bob'`).Scan(&bob); err != nil {
		t.Fatal(err)
	}
	if findings != 20 || exchanges != 20 || alice != 20 || bob != 20 {
		t.Fatalf("independent processes lost data: findings=%d exchanges=%d alice=%d bob=%d", findings, exchanges, alice, bob)
	}
}

func TestStoppedDatabaseBackupRestoresFindingsAndHistory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	f := finding.Finding{Scope: "disk", DedupeKey: "disk|fixture", Source: "sonarr", Severity: finding.Warning, Title: "Fixture"}
	if err := s.Apply(ctx, []finding.Finding{f}, []string{"disk"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveExchange(ctx, "fixture", "question", "answer", "[]", now); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.sqlite")
	if err := os.WriteFile(backup, data, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close() }()
	events, err := restored.Pending(ctx, now, time.Hour)
	if err != nil || len(events) != 1 || events[0].Finding.Title != "Fixture" {
		t.Fatalf("restored findings: %+v, %v", events, err)
	}
	var count int
	if err := restored.db.QueryRow(`SELECT COUNT(*) FROM exchanges WHERE conversation = 'fixture'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("restored history count = %d, %v", count, err)
	}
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

func TestPhase1DatabaseUpgradesInPlaceAndNewerOnesAreRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// The exact Phase 1 schema: no user_version, no run_id or status columns.
	for _, statement := range []string{
		`CREATE TABLE findings (dedupe_key TEXT PRIMARY KEY, scope TEXT NOT NULL, source TEXT NOT NULL, severity TEXT NOT NULL,
			title TEXT NOT NULL, detail TEXT NOT NULL, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, notified_at INTEGER,
			escalated INTEGER NOT NULL DEFAULT 0, resolved_at INTEGER, resolve_notified INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE runs (id INTEGER PRIMARY KEY, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL, findings INTEGER NOT NULL, errors TEXT NOT NULL)`,
		`CREATE TABLE progress (key TEXT PRIMARY KEY, value TEXT NOT NULL, since INTEGER NOT NULL, seen INTEGER NOT NULL)`,
		`CREATE TABLE exchanges (id INTEGER PRIMARY KEY, conversation TEXT NOT NULL, created_at INTEGER NOT NULL, question TEXT NOT NULL, answer TEXT NOT NULL, tools TEXT NOT NULL)`,
		`INSERT INTO findings VALUES ('disk|/x', 'disk', 'sonarr', 'warning', 'Low disk', 'detail', 1, 2, 3, 0, NULL, 0)`,
		`INSERT INTO runs VALUES (1, 10, 20, 1, '[]')`,
	} {
		if _, err := old.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var title, runID string
	if err := s.db.QueryRow(`SELECT title FROM findings`).Scan(&title); err != nil || title != "Low disk" {
		t.Fatalf("finding lost in upgrade: %q %v", title, err)
	}
	if err := s.db.QueryRow(`SELECT run_id FROM runs WHERE id = 1`).Scan(&runID); err != nil || runID != "" {
		t.Fatalf("old run not preserved with default: %q %v", runID, err)
	}
	if err := s.RecordRun(ctx, "abc123", time.Now(), time.Now(), 2, obs.Partial, []string{"check: failed"}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM runs WHERE run_id = 'abc123'`).Scan(&status); err != nil || status != "partial" {
		t.Fatalf("run outcome not stored: %q %v", status, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening is idempotent, and a database from a newer release is refused untouched.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer database accepted: %v", err)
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

func TestFamilyHistoryIsolatedAndDeletable(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Unix(100, 0)
	if err := s.SaveFamilyExchange(ctx, "alice", "alice-chat", "q1", "a1", "[]", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFamilyExchange(ctx, "alice", "alice-older-chat", "old", "old", "[]", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFamilyExchange(ctx, "bob", "bob-chat", "q2", "a2", "[]", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFamilyExchange(ctx, "alice", "bob-chat", "forged", "forged", "[]", now); err == nil {
		t.Fatal("cross-user conversation was accepted")
	}
	if err := s.DeleteFamilyHistory(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	var aliceCount, bobCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM family_exchanges WHERE user_id='alice'`).Scan(&aliceCount); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM family_exchanges WHERE user_id='bob'`).Scan(&bobCount); err != nil {
		t.Fatal(err)
	}
	if aliceCount != 0 || bobCount != 1 {
		t.Fatalf("family deletion leaked or failed: alice=%d bob=%d", aliceCount, bobCount)
	}
}

func TestFamilyHistoryReturnsLatestExchangesInOrder(t *testing.T) {
	s, ctx := open(t), context.Background()
	for i := range 101 {
		if err := s.SaveFamilyExchange(ctx, "alice", "conversation",
			fmt.Sprintf("question-%03d", i), "answer", "[]", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	history, err := s.FamilyHistory(ctx, "alice")
	if err != nil || len(history) != 100 || history[0].Question != "question-001" || history[99].Question != "question-100" {
		t.Fatalf("unexpected bounded history: length=%d error=%v", len(history), err)
	}
}

func TestConcurrentFamilyStorageWrites(t *testing.T) {
	s, ctx := open(t), context.Background()
	var wg sync.WaitGroup
	failures := make(chan error, 40)
	for i := range 20 {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			failures <- s.SaveFamilyExchange(ctx, "alice", "alice-chat",
				fmt.Sprintf("alice-%d", i), "answer", "[]", time.Unix(int64(i), 0))
		}(i)
		go func(i int) {
			defer wg.Done()
			failures <- s.SaveFamilyExchange(ctx, "bob", "bob-chat",
				fmt.Sprintf("bob-%d", i), "answer", "[]", time.Unix(int64(i), 0))
		}(i)
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Error(err)
		}
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM family_exchanges`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 40 {
		t.Fatalf("concurrent family writes lost data: %d", count)
	}
}

const testApprovalItem = "12345678123412341234123456789abc"
const testApprovalTarget = "jellyfin:99999999999999999999999999999999:episode:" + testApprovalItem

func testClaimTime(now time.Time) func() (time.Time, bool) {
	return func() (time.Time, bool) { return now, true }
}

func TestOneAttemptPersistsAcrossStoresAndRestart(t *testing.T) {
	ctx, now := context.Background(), time.Now().Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "state.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if err := first.EnableLiveTarget(ctx, "12345678-1234-1234-1234-123456789ABC", now); err != nil {
		t.Fatal(err)
	}
	if err := second.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
		t.Fatalf("equivalent GUID rejected: %v", err)
	}
	if err := second.EnableLiveTarget(ctx, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", now); err == nil {
		t.Fatal("different target replaced authorization")
	}
	for _, id := range []string{"p1", "p2"} {
		proposal := ApprovalProposal{ID: id, Action: EpisodeMetadataRefreshAction,
			TargetRef:   "jellyfin:99999999-9999-9999-9999-999999999999:episode:12345678-1234-1234-1234-123456789ABC",
			PreviewJSON: `{}`, CreatorSessionRef: "session-1", State: approval.Proposed,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
		if err := first.CreateProposal(ctx, proposal); err != nil {
			t.Fatal(err)
		}
		if err := first.TransitionProposal(ctx, id, "", approval.Approved, "session-1", "approved",
			approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
			t.Fatal(err)
		}
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true, RateLimitAvailable: true, AuditAvailable: true}
	results := make(chan error, 2)
	go func() { results <- first.ClaimDispatch(ctx, "p1", "a1", "session-1", evidence, testClaimTime(now)) }()
	go func() { results <- second.ClaimDispatch(ctx, "p2", "a2", "session-1", evidence, testClaimTime(now)) }()
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected exactly one claim, got %v and %v", a, b)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if err := reopened.EnableLiveTarget(ctx, testApprovalItem, now.Add(time.Hour)); err == nil {
		t.Fatal("restart re-enabled consumed authorization")
	}
	for _, id := range []string{"p1", "p2"} {
		if err := reopened.ClaimDispatch(ctx, id, "after-restart-"+id, "session-1", evidence,
			testClaimTime(now.Add(20*time.Minute))); err == nil {
			t.Fatal("restart allowed a second attempt")
		}
	}
}

func TestClaimChecksSessionAndAuthorizationBeforeConsuming(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	proposal := ApprovalProposal{ID: "owned", Action: EpisodeMetadataRefreshAction,
		TargetRef: testApprovalTarget, PreviewJSON: `{}`, CreatorSessionRef: "owner",
		State: approval.Proposed, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	approve := approval.Evidence{AdminSessionValid: true, ExactPreview: true}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "other", "approved", approve, now); err == nil {
		t.Fatal("another session approved the proposal")
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "owner", "approved", approve, now); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
		t.Fatal(err)
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true, RateLimitAvailable: true, AuditAvailable: true}
	if err := s.ClaimDispatch(ctx, proposal.ID, "other", "other", evidence, testClaimTime(now)); err == nil {
		t.Fatal("another session claimed the proposal")
	}
	checks := 0
	expiring := func() (time.Time, bool) {
		checks++
		return now, checks == 1
	}
	if err := s.ClaimDispatch(ctx, proposal.ID, "expired", "owner", evidence, expiring); err == nil || checks != 2 {
		t.Fatal("session expiration during claim was ignored")
	}
	if err := s.ClaimDispatch(ctx, proposal.ID, "owner", "owner", evidence, testClaimTime(now)); err != nil {
		t.Fatalf("rejected claims consumed authorization: %v", err)
	}
}

func TestCheckedSeriesProposalRollsBackOnSessionExpiry(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	proposal := ApprovalProposal{ID: "series", Action: SonarrSeriesAddAction, TargetRef: "sonarr:tvdb:123",
		PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	invalid := func() (time.Time, bool) { return now, false }
	if err := s.CreateProposalChecked(ctx, proposal, invalid); !errors.Is(err, ErrApprovalSessionExpired) {
		t.Fatalf("expired session created proposal: %v", err)
	}
	if _, err := s.GetProposal(ctx, proposal.ID); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("rolled-back proposal persisted: %v", err)
	}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true}
	if err := s.TransitionProposalChecked(ctx, proposal.ID, "", approval.Approved, "owner", "approved", evidence, now, invalid); !errors.Is(err, ErrApprovalSessionExpired) {
		t.Fatalf("expired session confirmed proposal: %v", err)
	}
	expired := func() (time.Time, bool) { return now.Add(time.Minute), true }
	if err := s.TransitionProposalChecked(ctx, proposal.ID, "", approval.Approved, "owner", "approved", evidence, now, expired); !errors.Is(err, approval.ErrExpiredProposal) {
		t.Fatalf("expired proposal was confirmed: %v", err)
	}
	got, err := s.GetProposal(ctx, proposal.ID)
	events, auditErr := s.ApprovalAuditEvents(ctx, proposal.ID)
	if err != nil || auditErr != nil || got.State != approval.Proposed || len(events) != 1 {
		t.Fatalf("failed transition persisted: state=%s events=%d", got.State, len(events))
	}
}

func TestSeriesProposalRejectsNoncanonicalTarget(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now()
	for _, target := range []string{"sonarr:tvdb:0", "sonarr:tvdb:0123", "sonarr:tvdb:2147483648", testApprovalTarget} {
		proposal := ApprovalProposal{ID: "series", Action: SonarrSeriesAddAction, TargetRef: target,
			PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
			CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
		if err := s.CreateProposal(ctx, proposal); err == nil {
			t.Fatalf("accepted noncanonical series target %q", target)
		}
	}
}

func TestSeriesProposalCannotUseEpisodeDispatch(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
		t.Fatal(err)
	}
	proposal := ApprovalProposal{ID: "series", Action: SonarrSeriesAddAction, TargetRef: "sonarr:tvdb:123",
		PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "owner", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_proposals SET target_ref = ? WHERE id = ?`, testApprovalTarget, proposal.ID); err != nil {
		t.Fatal(err)
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true, RateLimitAvailable: true, AuditAvailable: true}
	if err := s.ClaimDispatch(ctx, proposal.ID, "attempt", "owner", evidence, testClaimTime(now)); err == nil {
		t.Fatal("series proposal used the episode dispatch path")
	}
}

func seedFutureSeriesProposal(t *testing.T, s *Store, id, target string, now time.Time) {
	t.Helper()
	ctx := context.Background()
	proposal := ApprovalProposal{ID: id, Action: SonarrSeriesAddLiveAction, TargetRef: target,
		PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := s.CreateLiveSeriesProposalChecked(ctx, proposal, testClaimTime(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, id, "", approval.Approved, "owner", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
		t.Fatal(err)
	}
}

func seriesClaimEvidence() approval.Evidence {
	return approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true}
}

func TestLiveSeriesRolloutBindsTargetAndEndpoint(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	endpoint := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	if err := s.EnableLiveSeriesTarget(ctx, 123, endpoint, now); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLiveSeriesTarget(ctx, 123, endpoint, now); err != nil {
		t.Fatalf("same authorization was not reusable before a claim: %v", err)
	}
	if err := s.EnableLiveSeriesTarget(ctx, 456, endpoint, now); err == nil {
		t.Fatal("a different target replaced the authorization")
	}
	if err := s.EnableLiveSeriesTarget(ctx, 123, other, now); err == nil {
		t.Fatal("a different endpoint replaced the authorization")
	}
	proposal := ApprovalProposal{ID: "live", Action: SonarrSeriesAddLiveAction, TargetRef: "sonarr:tvdb:123",
		PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute)}
	if err := s.CreateLiveSeriesProposalChecked(ctx, proposal, testClaimTime(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposalChecked(ctx, proposal.ID, "", approval.Approved, "owner", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now, testClaimTime(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimSeriesAdd(ctx, proposal.ID, "wrong", "owner", other, seriesClaimEvidence(), testClaimTime(now), ""); err == nil {
		t.Fatal("a different endpoint claimed the rollout")
	}
	// A rollout enabled after the owner's pause must still be refused at claim time.
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_settings SET value = 1 WHERE key = 'series_adds_paused'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimSeriesAdd(ctx, proposal.ID, "paused", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), ""); err == nil {
		t.Fatal("a claim succeeded while series additions were paused")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_settings SET value = 0 WHERE key = 'series_adds_paused'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimSeriesAdd(ctx, proposal.ID, "attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLiveSeriesTarget(ctx, 123, endpoint, now); err == nil {
		t.Fatal("a consumed rollout was re-enabled")
	}
}

func (s *Store) claimSeriesAdd(ctx context.Context, id, attemptID, actor string,
	evidence approval.Evidence, authorize func() (time.Time, bool)) error {
	return s.claimSeriesAddMode(ctx, id, attemptID, actor, "", evidence, authorize, false, 0, "", nil)
}

func TestSeriesAddClaimRejectsTestConfirmationAndMissingGates(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	target := "sonarr:tvdb:123"
	proposal := ApprovalProposal{ID: "test", Action: SonarrSeriesAddLiveAction, TargetRef: target,
		PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := s.CreateProposal(ctx, proposal); err == nil {
		t.Fatal("generic API accepted a live series-add proposal")
	}
	proposal.Action = SonarrSeriesAddAction
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "owner", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sonarr_series_add_rollout(id, target_ref, enabled, created_at)
		VALUES (1, ?, 1, ?)`, target, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, proposal.ID, "test-attempt", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("test-only confirmation authorized a live attempt")
	}
	seedFutureSeriesProposal(t, s, "future", target, now)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sonarr_series_add_rollout WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, "future", "missing", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("claim succeeded without a rollout authorization")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sonarr_series_add_rollout(id, target_ref, enabled, created_at)
		VALUES (1, ?, 0, ?)`, target, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, "future", "disabled", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("claim succeeded while the series switch was disabled")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET enabled = 1, target_ref = 'sonarr:tvdb:456'`); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, "future", "different", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("claim succeeded for a different authorized target")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET target_ref = ?`, target); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, "future", "global-disabled", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("claim succeeded while the global switch was disabled")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_settings SET value = 1 WHERE key = 'live_actions_enabled'`); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, "future", "other", "other", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("another session claimed the proposal")
	}
	if err := s.claimSeriesAdd(ctx, "future", "early", "owner", seriesClaimEvidence(), testClaimTime(now.Add(-time.Millisecond))); err == nil {
		t.Fatal("claim succeeded before proposal creation")
	}
	checks := 0
	revoked := func() (time.Time, bool) { checks++; return now, checks == 1 }
	if err := s.claimSeriesAdd(ctx, "future", "revoked", "owner", seriesClaimEvidence(), revoked); !errors.Is(err, ErrApprovalSessionExpired) || checks != 2 {
		t.Fatalf("revoked session was not rejected at commit: checks=%d err=%v", checks, err)
	}
	checks = 0
	expired := func() (time.Time, bool) { checks++; return now.Add(time.Duration(checks-1) * time.Minute), true }
	if err := s.claimSeriesAdd(ctx, "future", "expired", "owner", seriesClaimEvidence(), expired); !errors.Is(err, approval.ErrExpiredProposal) || checks != 2 {
		t.Fatalf("expiry during claim was not rejected: checks=%d err=%v", checks, err)
	}
	checks = 0
	clockBack := func() (time.Time, bool) { checks++; return now.Add(-time.Duration(checks-1) * time.Millisecond), true }
	if err := s.claimSeriesAdd(ctx, "future", "clock-back", "owner", seriesClaimEvidence(), clockBack); err == nil || checks != 2 {
		t.Fatalf("backwards clock was not rejected: checks=%d err=%v", checks, err)
	}
	incomplete := seriesClaimEvidence()
	incomplete.AllowlistVerified = false
	if err := s.claimSeriesAdd(ctx, "future", "incomplete", "owner", incomplete, testClaimTime(now)); !errors.Is(err, approval.ErrIncompleteChecks) {
		t.Fatalf("incomplete evidence was not rejected: %v", err)
	}
	var attempts int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("failed claims persisted attempts: count=%d err=%v", attempts, err)
	}
	got, err := s.GetProposal(ctx, "future")
	events, auditErr := s.ApprovalAuditEvents(ctx, "future")
	if err != nil || auditErr != nil || got.State != approval.Approved || len(events) != 2 {
		t.Fatalf("failed claims changed proposal or audit: state=%s events=%d err=%v auditErr=%v", got.State, len(events), err, auditErr)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO approval_attempts(id, proposal_id, server_ref, state, created_at)
		VALUES ('collision', 'test', 'other', ?, ?)`, string(approval.Failed), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.claimSeriesAdd(ctx, "future", "collision", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("attempt ID collision did not block the claim")
	}
	got, err = s.GetProposal(ctx, "future")
	var claimed sql.NullString
	claimErr := s.db.QueryRowContext(ctx, `SELECT attempt_id FROM sonarr_series_add_rollout WHERE id = 1`).Scan(&claimed)
	events, auditErr = s.ApprovalAuditEvents(ctx, "future")
	if err != nil || claimErr != nil || auditErr != nil || got.State != approval.Approved || claimed.Valid || len(events) != 2 {
		t.Fatalf("failed insert did not roll back: state=%s claimed=%t events=%d err=%v claimErr=%v auditErr=%v",
			got.State, claimed.Valid, len(events), err, claimErr, auditErr)
	}
	if err := s.claimSeriesAdd(ctx, "future", "valid", "owner", seriesClaimEvidence(), testClaimTime(now)); err != nil {
		t.Fatalf("failed claims consumed authorization: %v", err)
	}
}

func TestSeriesAddOutcomeNeverAllowsAnotherAttempt(t *testing.T) {
	for _, tc := range []struct {
		state    approval.State
		outcome  string
		evidence approval.Evidence
	}{
		{approval.Accepted, "accepted", approval.Evidence{VerifiedAcceptance: true}},
		{approval.Failed, "failed", approval.Evidence{DefiniteRejection: true}},
		{approval.Unknown, "unknown", approval.Evidence{AmbiguousResponse: true}},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			s, ctx := open(t), context.Background()
			now := time.Now().Truncate(time.Millisecond)
			target := "sonarr:tvdb:123"
			seedFutureSeriesProposal(t, s, "first", target, now)
			seedFutureSeriesProposal(t, s, "second", target, now)
			if _, err := s.db.ExecContext(ctx, `INSERT INTO sonarr_series_add_rollout(id, target_ref, enabled, created_at)
				VALUES (1, ?, 1, ?)`, target, now.UnixMilli()); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE approval_settings SET value = 1 WHERE key = 'live_actions_enabled'`); err != nil {
				t.Fatal(err)
			}
			if err := s.claimSeriesAdd(ctx, "first", "attempt", "owner", seriesClaimEvidence(), testClaimTime(now)); err != nil {
				t.Fatal(err)
			}
			if err := s.TransitionProposal(ctx, "first", "attempt", tc.state, "owner", tc.outcome, tc.evidence, now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET attempt_id = NULL`); err != nil {
				t.Fatal(err)
			}
			if err := s.claimSeriesAdd(ctx, "second", "retry", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
				t.Fatalf("a %s attempt allowed another claim", tc.state)
			}
		})
	}
}

func TestSeriesAddClaimPersistsAcrossStoresAndRecovery(t *testing.T) {
	ctx, now := context.Background(), time.Now().Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "state.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	target := "sonarr:tvdb:123"
	for _, id := range []string{"p1", "p2"} {
		seedFutureSeriesProposal(t, first, id, target, now)
	}
	if _, err := first.db.ExecContext(ctx, `INSERT INTO sonarr_series_add_rollout(id, target_ref, enabled, created_at)
		VALUES (1, ?, 1, ?)`, target, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := first.db.ExecContext(ctx, `UPDATE approval_settings SET value = 1 WHERE key = 'live_actions_enabled'`); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	start := make(chan struct{})
	go func() {
		<-start
		results <- first.claimSeriesAdd(ctx, "p1", "a1", "owner", seriesClaimEvidence(), testClaimTime(now))
	}()
	go func() {
		<-start
		results <- second.claimSeriesAdd(ctx, "p2", "a2", "owner", seriesClaimEvidence(), testClaimTime(now))
	}()
	close(start)
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected exactly one series-add claim, got %v and %v", a, b)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if err := reopened.RecoverDispatching(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var proposalID, attemptID, attemptState string
	if err := reopened.db.QueryRowContext(ctx, `SELECT proposal_id, id, state FROM approval_attempts WHERE server_ref = ?`,
		sonarrSeriesAttemptScope).Scan(&proposalID, &attemptID, &attemptState); err != nil {
		t.Fatal(err)
	}
	got, err := reopened.GetProposal(ctx, proposalID)
	events, auditErr := reopened.ApprovalAuditEvents(ctx, proposalID)
	if err != nil || auditErr != nil || got.State != approval.Unknown || attemptState != string(approval.Unknown) ||
		len(events) != 4 || events[3].AttemptID != attemptID || events[3].Outcome != "unknown_on_restart" {
		t.Fatalf("interrupted claim not recovered: state=%s attempt=%s events=%d err=%v auditErr=%v",
			got.State, attemptState, len(events), err, auditErr)
	}
	// Even accidentally re-arming the rollout row cannot erase the prior attempt.
	if _, err := reopened.db.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET attempt_id = NULL, enabled = 1`); err != nil {
		t.Fatal(err)
	}
	remaining := "p1"
	if proposalID == remaining {
		remaining = "p2"
	}
	if err := reopened.claimSeriesAdd(ctx, remaining, "retry", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("unknown attempt was retried after reopening and re-arming")
	}
	seedFutureSeriesProposal(t, reopened, "different", "sonarr:tvdb:456", now)
	if _, err := reopened.db.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET target_ref = 'sonarr:tvdb:456'`); err != nil {
		t.Fatal(err)
	}
	if err := reopened.claimSeriesAdd(ctx, "different", "another-target", "owner", seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("a different target bypassed the global series attempt barrier")
	}
	var count int
	if err := reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts WHERE server_ref = ?`, sonarrSeriesAttemptScope).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unexpected series attempt count: count=%d err=%v", count, err)
	}
}

func TestSeriesAddKillSwitchDisablesRollout(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sonarr_series_add_rollout(id, target_ref, enabled, created_at)
		VALUES (1, 'sonarr:tvdb:123', 1, ?)`, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLiveActionsEnabled(ctx, false, now); err != nil {
		t.Fatal(err)
	}
	var enabled int
	if err := s.db.QueryRowContext(ctx, `SELECT enabled FROM sonarr_series_add_rollout WHERE id = 1`).Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("series rollout still enabled: value=%d err=%v", enabled, err)
	}
}

func TestGenericTransitionCannotClaimDispatch(t *testing.T) {
	for _, action := range []string{EpisodeMetadataRefreshAction, SonarrSeriesAddAction} {
		t.Run(action, func(t *testing.T) {
			s, ctx := open(t), context.Background()
			now := time.Now().Truncate(time.Millisecond)
			target := testApprovalTarget
			if action == SonarrSeriesAddAction {
				target = "sonarr:tvdb:123"
			}
			proposal := ApprovalProposal{ID: "proposal", Action: action, TargetRef: target,
				PreviewJSON: `{}`, CreatorSessionRef: "owner", State: approval.Proposed,
				CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
			if err := s.CreateProposal(ctx, proposal); err != nil {
				t.Fatal(err)
			}
			if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "owner", "approved",
				approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
				t.Fatal(err)
			}
			evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
				LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
				RateLimitAvailable: true, AuditAvailable: true}
			if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Dispatching, "owner", "dispatch_claimed", evidence, now); err == nil {
				t.Fatal("generic transition bypassed dispatch claim")
			}
			if err := s.TransitionProposalChecked(ctx, proposal.ID, "", approval.Dispatching, "owner", "dispatch_claimed", evidence, now, testClaimTime(now)); err == nil {
				t.Fatal("checked transition bypassed dispatch claim")
			}
			got, err := s.GetProposal(ctx, proposal.ID)
			events, auditErr := s.ApprovalAuditEvents(ctx, proposal.ID)
			if err != nil || auditErr != nil || got.State != approval.Approved || len(events) != 2 {
				t.Fatalf("rejected dispatch changed proposal or audit: state=%s events=%d err=%v auditErr=%v", got.State, len(events), err, auditErr)
			}
		})
	}
}

func TestDispatchOutcomeRequiresMatchingAttempt(t *testing.T) {
	ctx, now := context.Background(), time.Now().Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	proposal := ApprovalProposal{ID: "proposal", Action: EpisodeMetadataRefreshAction,
		TargetRef: testApprovalTarget, PreviewJSON: `{}`, CreatorSessionRef: "owner",
		State: approval.Proposed, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "owner", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
		t.Fatal(err)
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true}
	if err := s.ClaimDispatch(ctx, proposal.ID, "attempt", "owner", evidence, testClaimTime(now)); err != nil {
		t.Fatal(err)
	}
	unknown := approval.Evidence{AmbiguousResponse: true}
	for _, attempt := range []string{"", "wrong"} {
		if err := s.TransitionProposal(ctx, proposal.ID, attempt, approval.Unknown, "owner", "unknown", unknown, now); err == nil {
			t.Fatalf("outcome accepted without matching attempt %q", attempt)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_attempts SET state = ? WHERE id = ?`, string(approval.Accepted), "attempt"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "attempt", approval.Unknown, "owner", "unknown", unknown, now); err == nil {
		t.Fatal("outcome accepted for attempt in a different state")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_attempts SET state = ? WHERE id = ?`, string(approval.Dispatching), "attempt"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "attempt", approval.Unknown, "owner", "unknown", unknown, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	got, err := reopened.GetProposal(ctx, proposal.ID)
	var attemptState string
	attemptErr := reopened.db.QueryRowContext(ctx, `SELECT state FROM approval_attempts WHERE id = ?`, "attempt").Scan(&attemptState)
	events, auditErr := reopened.ApprovalAuditEvents(ctx, proposal.ID)
	if err != nil || attemptErr != nil || auditErr != nil || got.State != approval.Unknown || attemptState != string(approval.Unknown) ||
		len(events) != 4 || events[3].AttemptID != "attempt" || events[3].Outcome != "unknown" {
		t.Fatalf("unknown outcome not durable: proposal=%s attempt=%s events=%d err=%v attemptErr=%v auditErr=%v",
			got.State, attemptState, len(events), err, attemptErr, auditErr)
	}
	freshNow := now.Add(30 * time.Minute)
	fresh := ApprovalProposal{ID: "fresh", Action: EpisodeMetadataRefreshAction,
		TargetRef: testApprovalTarget, PreviewJSON: `{}`, CreatorSessionRef: "owner",
		State: approval.Proposed, CreatedAt: freshNow, ExpiresAt: freshNow.Add(time.Minute)}
	if err := reopened.CreateProposal(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if err := reopened.TransitionProposal(ctx, fresh.ID, "", approval.Approved, "owner", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true}, freshNow); err != nil {
		t.Fatal(err)
	}
	if err := reopened.ClaimDispatch(ctx, fresh.ID, "retry", "owner", evidence, testClaimTime(freshNow)); err == nil {
		t.Fatal("new proposal retried an unknown attempt after restart")
	}
	var attempts int
	if err := reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts`).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("unexpected attempt count after retry: count=%d err=%v", attempts, err)
	}
}

func TestLegacyAttemptsPreventNewRolloutBinding(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now()
	proposal := ApprovalProposal{ID: "legacy", Action: EpisodeMetadataRefreshAction,
		TargetRef: testApprovalTarget, PreviewJSON: `{}`, CreatorSessionRef: "owner",
		State: approval.Proposed, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO approval_attempts(id, proposal_id, server_ref, state, created_at)
		VALUES ('legacy-attempt', ?, ?, ?, ?)`, proposal.ID, testApprovalTarget, string(approval.Failed), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err == nil {
		t.Fatal("prior attempt did not block a new authorization binding")
	}
	if err := s.SetLiveActionsEnabled(ctx, true, now); err == nil {
		t.Fatal("unbound kill-switch enablement was accepted")
	}
	enabled, err := s.LiveActionsEnabled(ctx)
	if err != nil || enabled {
		t.Fatalf("legacy database gate changed: enabled=%v err=%v", enabled, err)
	}
}

func TestApprovalProposalLifecycleAndAtomicClaim(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	proposal := ApprovalProposal{
		ID:                "proposal-1",
		Action:            EpisodeMetadataRefreshAction,
		TargetRef:         testApprovalTarget,
		PreviewJSON:       `{"itemId":"synthetic","mode":"Default"}`,
		CreatorSessionRef: "session-1",
		State:             approval.Proposed,
		CreatedAt:         now,
		ExpiresAt:         now.Add(5 * time.Minute),
	}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProposal(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != approval.Proposed || got.TargetRef != proposal.TargetRef {
		t.Fatalf("proposal = %+v", got)
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved,
		"session-1", "approved", evidence, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	claimEvidence := approval.Evidence{
		AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true,
	}
	if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, attemptID := range []string{"attempt-a", "attempt-b"} {
		wg.Add(1)
		go func(attemptID string) {
			defer wg.Done()
			results <- s.ClaimDispatch(ctx, proposal.ID, attemptID,
				"session-1", claimEvidence, testClaimTime(now.Add(2*time.Second)))
		}(attemptID)
	}
	wg.Wait()
	close(results)
	var successes, failures int
	for err := range results {
		if err == nil {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("atomic claims: successes=%d failures=%d", successes, failures)
	}
	claimed, err := s.GetProposal(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.State != approval.Dispatching {
		t.Fatalf("claimed state = %s", claimed.State)
	}
	var auditCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM approval_audit WHERE proposal_id = ?`,
		proposal.ID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 3 {
		t.Fatalf("audit event count = %d, want 3", auditCount)
	}
	events, err := s.ApprovalAuditEvents(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 ||
		events[0].Outcome != "proposed" ||
		events[1].Outcome != "approved" ||
		events[2].Outcome != "dispatch_claimed" {
		t.Fatalf("unexpected approval audit trail: %+v", events)
	}
}

func TestStartupRecoveryTurnsDispatchingUnknown(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	proposal := ApprovalProposal{
		ID: "proposal-crash", Action: EpisodeMetadataRefreshAction,
		TargetRef: testApprovalTarget, PreviewJSON: `{"itemId":"synthetic"}`,
		CreatorSessionRef: "session-1", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved,
		"session-1", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true},
		now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimDispatch(ctx, proposal.ID, "attempt-crash",
		"session-1",
		approval.Evidence{
			AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
			LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
			RateLimitAvailable: true, AuditAvailable: true,
		},
		testClaimTime(now.Add(2*time.Second))); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverDispatching(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProposal(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != approval.Unknown {
		t.Fatalf("recovered state = %s, want unknown", got.State)
	}
	var attemptState, auditOutcome string
	if err := s.db.QueryRow(`SELECT state FROM approval_attempts WHERE id = 'attempt-crash'`).Scan(&attemptState); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT outcome FROM approval_audit
		WHERE proposal_id = ? AND attempt_id = 'attempt-crash' ORDER BY id DESC LIMIT 1`,
		proposal.ID).Scan(&auditOutcome); err != nil {
		t.Fatal(err)
	}
	if attemptState != string(approval.Unknown) || auditOutcome != "unknown_on_restart" {
		t.Fatalf("attempt=%q outcome=%q", attemptState, auditOutcome)
	}
}

func TestApprovalReplayAndExpiryFailClosed(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	proposal := ApprovalProposal{
		ID: "proposal-expired", Action: EpisodeMetadataRefreshAction,
		TargetRef: "jellyfin:episode:synthetic", PreviewJSON: `{"itemId":"synthetic"}`,
		CreatorSessionRef: "session-1", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute),
	}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved,
		"session-1", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true},
		now.Add(2*time.Minute)); err == nil {
		t.Fatal("expired proposal was approved")
	}
	got, err := s.GetProposal(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != approval.Proposed {
		t.Fatalf("expired proposal state changed to %s", got.State)
	}
}

func TestKillSwitchDefaultsOffAndInvalidatesPendingApproval(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	enabled, err := s.LiveActionsEnabled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("live actions were enabled by default")
	}
	proposal := ApprovalProposal{
		ID: "proposal-kill-switch", Action: EpisodeMetadataRefreshAction,
		TargetRef:         "jellyfin:99999999-9999-9999-9999-999999999999:episode:12345678-1234-1234-1234-123456789abc",
		PreviewJSON:       `{"itemId":"12345678-1234-1234-1234-123456789abc"}`,
		CreatorSessionRef: "session-1", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved,
		"session-1", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true},
		now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLiveActionsEnabled(ctx, false, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProposal(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != approval.Expired {
		t.Fatalf("kill switch left proposal in state %s", got.State)
	}
	events, err := s.ApprovalAuditEvents(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[len(events)-1].Outcome != "expired" ||
		events[len(events)-1].ActorSessionRef != "system" {
		t.Fatalf("unexpected kill-switch audit: %+v", events)
	}
}

func TestServerDispatchRateLimitBlocksSecondClaim(t *testing.T) {
	for _, tc := range []struct {
		name, serverRef string
		state           approval.State
		age             time.Duration
		wantError       string
	}{
		{"legacy different episode in flight", "jellyfin:99999999-9999-9999-9999-999999999999:episode:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", approval.Unknown, time.Hour, "in flight"},
		{"legacy different episode recent", "jellyfin:99999999-9999-9999-9999-999999999999:episode:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", approval.Failed, time.Minute, "rate limit"},
		{"canonical server recent", "jellyfin:99999999999999999999999999999999", approval.Failed, time.Minute, "rate limit"},
		{"other server recent", "jellyfin:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:episode:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", approval.Failed, time.Minute, "previous dispatch"},
		{"same server old failure", "jellyfin:99999999999999999999999999999999", approval.Failed, time.Hour, "previous dispatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctx := open(t), context.Background()
			now := time.Now().Truncate(time.Millisecond)
			if err := s.EnableLiveTarget(ctx, testApprovalItem, now); err != nil {
				t.Fatal(err)
			}
			proposal := ApprovalProposal{ID: "proposal-rate", Action: EpisodeMetadataRefreshAction,
				TargetRef: testApprovalTarget, PreviewJSON: `{}`, CreatorSessionRef: "session-1",
				State: approval.Proposed, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute)}
			if err := s.CreateProposal(ctx, proposal); err != nil {
				t.Fatal(err)
			}
			if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved, "session-1", "approved",
				approval.Evidence{AdminSessionValid: true, ExactPreview: true}, now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`INSERT INTO approval_attempts(id, proposal_id, server_ref, state, created_at)
				VALUES ('legacy', ?, ?, ?, ?)`, proposal.ID, tc.serverRef, string(tc.state), now.Add(-tc.age).UnixMilli()); err != nil {
				t.Fatal(err)
			}
			evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
				LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true, RateLimitAvailable: true, AuditAvailable: true}
			err := s.ClaimDispatch(ctx, proposal.ID, "attempt-new", "session-1", evidence, testClaimTime(now))
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("claim error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestClosedStoreBlocksDispatchClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	proposal := ApprovalProposal{
		ID: "proposal-storage-failure", Action: EpisodeMetadataRefreshAction,
		TargetRef:         "jellyfin:99999999-9999-9999-9999-999999999999:episode:12345678-1234-1234-1234-123456789abc",
		PreviewJSON:       `{"itemId":"12345678-1234-1234-1234-123456789abc"}`,
		CreatorSessionRef: "session-1", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}
	if err := s.CreateProposal(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, proposal.ID, "", approval.Approved,
		"session-1", "approved",
		approval.Evidence{AdminSessionValid: true, ExactPreview: true},
		now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	err = s.ClaimDispatch(ctx, proposal.ID, "attempt-storage-failure",
		"session-1",
		approval.Evidence{
			AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
			LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
			RateLimitAvailable: true, AuditAvailable: true,
		}, testClaimTime(now.Add(2*time.Second)))
	if err == nil {
		t.Fatal("closed store allowed a dispatch claim")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	got, err := reopened.GetProposal(ctx, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != approval.Approved {
		t.Fatalf("storage failure changed proposal state to %s", got.State)
	}
}
