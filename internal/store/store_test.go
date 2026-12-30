package store

import (
	"bufio"
	"context"
	"database/sql"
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
	if err := s.SaveFamilyExchange(ctx, "bob", "bob-chat", "q2", "a2", "[]", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFamilyExchange(ctx, "alice", "bob-chat", "forged", "forged", "[]", now); err == nil {
		t.Fatal("cross-user conversation was accepted")
	}
	if err := s.DeleteFamilyConversation(ctx, "alice", "alice-chat"); err != nil {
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
