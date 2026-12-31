package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
)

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
	claim := func(s *Store, proposal, attempt string) error {
		return s.ClaimDefaultSeriesAdd(ctx, proposal, attempt, "owner", endpoint, seriesClaimEvidence(), testClaimTime(now))
	}
	if err := claim(first, "one", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := claim(second, "two", "blocked-inflight"); err == nil {
		t.Fatal("concurrent series dispatch was accepted")
	}
	if err := first.TransitionProposal(ctx, "one", "a1", approval.Accepted, "owner", "accepted", approval.Evidence{VerifiedAcceptance: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := claim(second, "duplicate", "duplicate-attempt"); err == nil {
		t.Fatal("previously attempted target was accepted")
	}
	if err := claim(second, "two", "a2"); err != nil {
		t.Fatalf("new target rejected after acceptance: %v", err)
	}
	if err := second.TransitionProposal(ctx, "two", "a2", approval.Unknown, "owner", "unknown", approval.Evidence{AmbiguousResponse: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := first.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	if err := claim(first, "three", "blocked-unknown"); err == nil {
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
	if err := s.ClaimSeriesAdd(ctx, "legacy", "legacy-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionProposal(ctx, "legacy", "legacy-attempt", approval.Accepted, "owner", "accepted", approval.Evidence{VerifiedAcceptance: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	seedFutureSeriesProposal(t, s, "same", "sonarr:tvdb:123", now)
	if err := s.ClaimDefaultSeriesAdd(ctx, "same", "same-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now)); err == nil {
		t.Fatal("legacy attempt was ignored")
	}
	seedFutureSeriesProposal(t, s, "new", "sonarr:tvdb:456", now)
	if err := s.SetLiveActionsEnabled(ctx, false, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimDefaultSeriesAdd(ctx, "new", "disabled-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now)); err == nil {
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
	results := make(chan error, 2)
	for _, entry := range []struct {
		db *Store
		id string
	}{{first, "first"}, {second, "second"}} {
		go func(s *Store, id string) {
			<-start
			results <- s.ClaimDefaultSeriesAdd(ctx, id, id+"-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now))
		}(entry.db, entry.id)
	}
	close(start)
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected exactly one successful claim: %v, %v", a, b)
	}
}
