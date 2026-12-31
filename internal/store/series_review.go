package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
)

// SeriesAddSettleTime is how old an attempt must be before review, so that
// neither Marmalade nor Sonarr can still be working on it.
const SeriesAddSettleTime = 2 * time.Minute

const seriesAddReviewer = "owner-cli"

// StuckSeriesAdd is an attempt that blocks further series additions.
type StuckSeriesAdd struct {
	AttemptID   string
	ProposalID  string
	TargetRef   string
	PreviewJSON string
	State       approval.State
	CreatedAt   time.Time
}

// StuckSeriesAdds returns attempts with no known outcome, oldest first.
func (s *Store) StuckSeriesAdds(ctx context.Context) ([]StuckSeriesAdd, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.proposal_id, p.target_ref, p.preview_json, a.state, a.created_at
		FROM approval_attempts a JOIN approval_proposals p ON p.id = a.proposal_id
		WHERE p.action = ? AND a.state IN (?, ?) ORDER BY a.created_at, a.id`,
		SonarrSeriesAddLiveAction, string(approval.Dispatching), string(approval.Unknown))
	if err != nil {
		return nil, fmt.Errorf("could not read series-add attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var result []StuckSeriesAdd
	for rows.Next() {
		var item StuckSeriesAdd
		var created int64
		if err := rows.Scan(&item.AttemptID, &item.ProposalID, &item.TargetRef, &item.PreviewJSON, &item.State, &created); err != nil {
			return nil, fmt.Errorf("could not read series-add attempt: %w", err)
		}
		item.CreatedAt = time.UnixMilli(created)
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not read series-add attempts: %w", err)
	}
	return result, nil
}

// SeriesAddEndpoint is the fingerprint of the Sonarr that additions were sent to.
func (s *Store) SeriesAddEndpoint(ctx context.Context) (string, error) {
	var ref string
	err := s.db.QueryRowContext(ctx, `SELECT endpoint_ref FROM (
		SELECT 1 AS rank, endpoint_ref FROM sonarr_series_add_defaults
		UNION ALL SELECT 2, endpoint_ref FROM sonarr_series_add_rollout) ORDER BY rank LIMIT 1`).Scan(&ref)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("could not read series-add endpoint: %w", err)
	}
	return ref, nil
}

// ResolveSeriesAdd records the owner's check of Sonarr for a stuck attempt:
// verified when the series is listed, otherwise failed. It never sends anything.
func (s *Store) ResolveSeriesAdd(ctx context.Context, item StuckSeriesAdd, listed bool, now time.Time) error {
	if now.Sub(item.CreatedAt) < SeriesAddSettleTime {
		return fmt.Errorf("attempt is too recent to review; wait %s", SeriesAddSettleTime)
	}
	if item.State == approval.Dispatching {
		// Left behind by a process that stopped during the send.
		if err := s.TransitionProposal(ctx, item.ProposalID, item.AttemptID, approval.Unknown, seriesAddReviewer,
			"unknown", approval.Evidence{AmbiguousResponse: true}, now); err != nil {
			return err
		}
	}
	to, outcome, evidence := approval.Failed, "failed", approval.Evidence{OwnerReviewed: true}
	if listed {
		to, outcome, evidence = approval.Verified, "verified", approval.Evidence{AuthoritativeVerified: true}
	}
	return s.TransitionProposal(ctx, item.ProposalID, item.AttemptID, to, seriesAddReviewer, outcome, evidence, now)
}
