package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
)

func TestResolveSeriesAddUnblocksAfterReview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		crashed bool
		listed  bool
		want    approval.State
	}{
		{"unknown and absent", false, false, approval.Failed},
		{"interrupted and listed", true, true, approval.Verified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctx := open(t), context.Background()
			now, endpoint := time.Now().Truncate(time.Millisecond), strings.Repeat("a", 64)
			if err := s.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{"first", "again", "other"} {
				target := "sonarr:tvdb:123"
				if p == "other" {
					target = "sonarr:tvdb:456"
				}
				seedFutureSeriesProposal(t, s, p, target, now)
			}
			claim := func(proposal string, watermark int64) error {
				return s.ClaimDefaultSeriesAdd(ctx, proposal, proposal+"-attempt", "owner", endpoint, seriesClaimEvidence(), testClaimTime(now), watermark, "")
			}
			if err := claim("first", 0); err != nil {
				t.Fatal(err)
			}
			if !tc.crashed {
				if err := s.TransitionProposal(ctx, "first", "first-attempt", approval.Unknown, "owner", "unknown", approval.Evidence{AmbiguousResponse: true}, now); err != nil {
					t.Fatal(err)
				}
			}
			staleCheck, err := s.SeriesAddAuditWatermark(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stuck, err := s.StuckSeriesAdds(ctx)
			if err != nil || len(stuck) != 1 {
				t.Fatalf("stuck attempts = %v, %v", stuck, err)
			}
			if err := s.ResolveSeriesAdd(ctx, stuck[0], tc.listed, stuck[0].CreatedAt.Add(time.Second)); err == nil {
				t.Fatal("an attempt that may still be in flight was reviewed")
			}
			later := stuck[0].CreatedAt.Add(SeriesAddSettleTime)
			if err := s.ResolveSeriesAdd(ctx, stuck[0], tc.listed, later); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetProposal(ctx, "first")
			if err != nil || got.State != tc.want {
				t.Fatalf("state = %s, %v", got.State, err)
			}
			if err := s.ResolveSeriesAdd(ctx, stuck[0], tc.listed, later); err == nil {
				t.Fatal("review was recorded twice")
			}
			if err := claim("again", staleCheck); err == nil {
				t.Fatal("same series accepted with a Sonarr check older than the review")
			}
			fresh, err := s.SeriesAddAuditWatermark(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := claim("again", fresh); err != nil {
				t.Fatalf("same series still blocked after review: %v", err)
			}
		})
	}
}
