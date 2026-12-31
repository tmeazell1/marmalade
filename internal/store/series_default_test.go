package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/approval"
)

func TestHouseholdSeriesClaimRequiresCurrentAccount(t *testing.T) {
	s, ctx := open(t), context.Background()
	now, endpoint := time.Now().Truncate(time.Millisecond), strings.Repeat("a", 64)
	hash, err := bcrypt.GenerateFromPassword([]byte("generated-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateHouseholdAccount(ctx, "Alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, s, "series", "sonarr:tvdb:123", now)
	if err := s.RevokeHouseholdSessions(ctx, "Alice"); err != nil {
		t.Fatal(err)
	}
	claim := func(version int64) error {
		return s.ClaimDefaultHouseholdSeriesAdd(ctx, "series", "attempt", "owner", endpoint,
			seriesClaimEvidence(), testClaimTime(now), 0, "added-by-alice",
			HouseholdActionPrincipal{Name: "Alice", CredentialVersion: version})
	}
	if err := claim(1); !errors.Is(err, ErrApprovalSessionExpired) {
		t.Fatalf("revoked credential claimed dispatch: %v", err)
	}
	if err := s.SetHouseholdAccountDisabled(ctx, "Alice", true); err != nil {
		t.Fatal(err)
	}
	if err := claim(3); !errors.Is(err, ErrApprovalSessionExpired) {
		t.Fatalf("disabled account claimed dispatch: %v", err)
	}
	proposal, err := s.GetProposal(ctx, "series")
	if err != nil || proposal.State != approval.Approved {
		t.Fatalf("refused claim changed proposal: %+v %v", proposal, err)
	}
	if err := s.SetHouseholdAccountDisabled(ctx, "Alice", false); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimDefaultHouseholdSeriesAdd(ctx, "series", "spoofed", "owner", endpoint,
		seriesClaimEvidence(), testClaimTime(now), 0, "added-by-bob",
		HouseholdActionPrincipal{Name: "Alice", CredentialVersion: 4}); err == nil {
		t.Fatal("account claimed an addition for another requester")
	}
	if err := claim(4); err != nil {
		t.Fatalf("current account could not claim dispatch: %v", err)
	}
	events, err := s.ApprovalAuditEvents(ctx, "series")
	if err != nil || len(events) == 0 || events[len(events)-1].Requester != "added-by-alice" {
		t.Fatalf("requester was not recorded: %+v %v", events, err)
	}
}

func TestHouseholdSeriesClaimRejectsAmbiguousRequester(t *testing.T) {
	s, ctx := open(t), context.Background()
	now, endpoint := time.Now().Truncate(time.Millisecond), strings.Repeat("a", 64)
	hash, err := bcrypt.GenerateFromPassword([]byte("generated-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateHouseholdAccount(ctx, "Alice Smith", string(hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO household_accounts(name, password_hash) VALUES (?, ?)`, "Alice-Smith", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, s, "series", "sonarr:tvdb:123", now)
	err = s.ClaimDefaultHouseholdSeriesAdd(ctx, "series", "attempt", "owner", endpoint,
		seriesClaimEvidence(), testClaimTime(now), 0, "added-by-alice-smith",
		HouseholdActionPrincipal{Name: "Alice Smith", CredentialVersion: 1})
	if err == nil {
		t.Fatal("ambiguous requester label was accepted")
	}
	proposal, err := s.GetProposal(ctx, "series")
	if err != nil || proposal.State != approval.Approved {
		t.Fatalf("ambiguous requester changed proposal: %+v %v", proposal, err)
	}
}

func TestHouseholdClaimSerializesWithAccountDisable(t *testing.T) {
	ctx := context.Background()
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
	now, endpoint := time.Now().Truncate(time.Millisecond), strings.Repeat("a", 64)
	hash, err := bcrypt.GenerateFromPassword([]byte("generated-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.CreateHouseholdAccount(ctx, "Alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := first.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, first, "series", "sonarr:tvdb:123", now)
	started, release := make(chan struct{}), make(chan struct{})
	var startOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	authorize := func() (time.Time, bool) {
		startOnce.Do(func() {
			close(started)
			<-release
		})
		return now, true
	}
	claimed := make(chan error, 1)
	go func() {
		claimed <- first.ClaimDefaultHouseholdSeriesAdd(ctx, "series", "attempt", "owner", endpoint,
			seriesClaimEvidence(), authorize, 0, "added-by-alice",
			HouseholdActionPrincipal{Name: "Alice", CredentialVersion: 1})
	}()
	select {
	case <-started:
	case err := <-claimed:
		t.Fatalf("claim failed before authorization: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("claim did not reach authorization")
	}
	disabled := make(chan error, 1)
	go func() { disabled <- second.SetHouseholdAccountDisabled(ctx, "Alice", true) }()
	select {
	case err := <-disabled:
		t.Fatalf("disable completed during the dispatch transaction: %v", err)
	case <-time.After(75 * time.Millisecond):
	}
	unblock()
	if err := <-claimed; err != nil {
		t.Fatalf("authorized claim failed: %v", err)
	}
	if err := <-disabled; err != nil {
		t.Fatalf("disable after claim failed: %v", err)
	}
}

func TestDefaultSeriesAddDurableBarriersAcrossHandles(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	now := time.Now().Truncate(time.Millisecond)
	endpoint := strings.Repeat("a", 64)
	if err := first.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	if err := second.EnableDefaultSeriesAdds(ctx, strings.Repeat("b", 64)); err == nil {
		t.Fatal("changed endpoint was accepted")
	}
	for _, p := range []struct{ id, target string }{
		{"one", "sonarr:tvdb:123"}, {"duplicate", "sonarr:tvdb:123"},
		{"two", "sonarr:tvdb:456"}, {"three", "sonarr:tvdb:789"},
	} {
		seedFutureSeriesProposal(t, first, p.id, p.target, now)
	}
	claim := func(s *Store, proposal, attempt string, watermark int64) error {
		return s.ClaimDefaultSeriesAdd(ctx, proposal, attempt, "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), watermark, "")
	}
	before, err := first.SeriesAddAuditWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := claim(first, "one", "a1", before); err != nil {
		t.Fatal(err)
	}
	if err := claim(second, "two", "blocked-inflight", before); err == nil {
		t.Fatal("concurrent series dispatch was accepted")
	}
	if err := first.TransitionProposal(ctx, "one", "a1", approval.Accepted, "owner", "accepted", approval.Evidence{VerifiedAcceptance: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := claim(second, "duplicate", "stale-check", before); err == nil {
		t.Fatal("same target accepted after a stale Sonarr check")
	}
	after, err := second.SeriesAddAuditWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := claim(second, "duplicate", "duplicate-attempt", after); err != nil {
		t.Fatalf("same target rejected after a fresh check: %v", err)
	}
	if err := second.TransitionProposal(ctx, "duplicate", "duplicate-attempt", approval.Accepted, "owner", "accepted", approval.Evidence{VerifiedAcceptance: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := claim(second, "two", "a2", after); err != nil {
		t.Fatalf("new target rejected after acceptance: %v", err)
	}
	if err := second.TransitionProposal(ctx, "two", "a2", approval.Unknown, "owner", "unknown", approval.Evidence{AmbiguousResponse: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := first.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	if err := claim(first, "three", "blocked-unknown", after); err == nil {
		t.Fatal("unknown outcome did not block later dispatch")
	}
}

func TestDefaultSeriesAddHonorsExistingAttemptsAndKillSwitch(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	endpoint := strings.Repeat("a", 64)
	if err := s.EnableLiveSeriesTarget(ctx, 123, endpoint, now); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, s, "legacy", "sonarr:tvdb:123", now)
	if err := s.ClaimSeriesAdd(ctx, "legacy", "legacy-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, "legacy", "legacy-attempt", approval.Accepted, "owner", "accepted", approval.Evidence{VerifiedAcceptance: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, s, "same", "sonarr:tvdb:123", now)
	if err := s.ClaimDefaultSeriesAdd(ctx, "same", "same-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), 0, ""); err == nil {
		t.Fatal("legacy attempt after stale check was ignored")
	}
	seedFutureSeriesProposal(t, s, "new", "sonarr:tvdb:456", now)
	if err := s.SetLiveActionsEnabled(ctx, false, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimDefaultSeriesAdd(ctx, "new", "disabled-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), 0, ""); err == nil {
		t.Fatal("disabled additions accepted a claim")
	}
}

func TestDefaultSeriesAddConcurrentHandlesClaimOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	now, endpoint := time.Now().Truncate(time.Millisecond), strings.Repeat("a", 64)
	if err := first.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, first, "first", "sonarr:tvdb:123", now)
	seedFutureSeriesProposal(t, first, "second", "sonarr:tvdb:123", now)
	start := make(chan struct{})
	watermark, err := first.SeriesAddAuditWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, entry := range []struct {
		db *Store
		id string
	}{{first, "first"}, {second, "second"}} {
		go func(s *Store, id string) {
			<-start
			results <- s.ClaimDefaultSeriesAdd(ctx, id, id+"-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), watermark, "")
		}(entry.db, entry.id)
	}
	close(start)
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected exactly one successful claim: %v, %v", a, b)
	}
}
