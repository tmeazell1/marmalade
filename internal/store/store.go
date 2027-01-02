// Package store persists monitor state and chat history in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/dbmigrate"
	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/household"
	"github.com/tmeazell1/marmalade/internal/obs"
	_ "modernc.org/sqlite"
)

const (
	resolvedRetention = 30 * 24 * time.Hour
	runRetention      = 30 * 24 * time.Hour
	progressRetention = 7 * 24 * time.Hour
)

var (
	ErrProposalNotFound       = errors.New("approval proposal not found")
	ErrApprovalSessionExpired = errors.New("approval session is no longer valid")
)

type Store struct{ db *sql.DB }

const (
	EpisodeMetadataRefreshAction = approval.EpisodeMetadataRefreshAction
	SonarrSeriesAddAction        = approval.SonarrSeriesAddAction
	SonarrSeriesAddLiveAction    = "sonarr_series_add_live_v1"
	sonarrSeriesAttemptScope     = "sonarr:series-add:global"
)

type ApprovalProposal struct {
	ID                string
	Action            string
	TargetRef         string
	PreviewJSON       string
	CreatorSessionRef string
	State             approval.State
	CreatedAt         time.Time
	ExpiresAt         time.Time
}

type ApprovalAuditEvent struct {
	ID              int64
	ProposalID      string
	AttemptID       string
	EventType       string
	FromState       approval.State
	ToState         approval.State
	ActorSessionRef string
	TargetRef       string
	Outcome         string
	OccurredAt      time.Time
	Requester       string
}

type FamilyExchange struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

type HouseholdActionPrincipal struct {
	Name              string
	CredentialVersion int64
}

type HouseholdAdminAuditEvent struct {
	ID          int64
	Actor       string
	Action      string
	AccountName string
	OccurredAt  time.Time
}

// migrations are append-only. Version 1 is the Phase 1 schema (idempotent so it
// adopts existing databases); later versions must only add to it.
var migrations = []dbmigrate.Step{
	{
		`CREATE TABLE IF NOT EXISTS findings (
			dedupe_key TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			source TEXT NOT NULL,
			severity TEXT NOT NULL,
			title TEXT NOT NULL,
			detail TEXT NOT NULL,
			first_seen INTEGER NOT NULL,
			last_seen INTEGER NOT NULL,
			notified_at INTEGER,
			escalated INTEGER NOT NULL DEFAULT 0,
			resolved_at INTEGER,
			resolve_notified INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS runs (
			id INTEGER PRIMARY KEY,
			started_at INTEGER NOT NULL,
			finished_at INTEGER NOT NULL,
			findings INTEGER NOT NULL,
			errors TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS progress (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			since INTEGER NOT NULL,
			seen INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS exchanges (
			id INTEGER PRIMARY KEY,
			conversation TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			question TEXT NOT NULL,
			answer TEXT NOT NULL,
			tools TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS exchanges_created ON exchanges(created_at)`,
	},
	{
		// Correlation ID and overall outcome, so a failed or partial run can be diagnosed.
		`ALTER TABLE runs ADD COLUMN run_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN status TEXT NOT NULL DEFAULT ''`,
	},
	{
		`CREATE TABLE approval_proposals (
			id TEXT PRIMARY KEY,
			action TEXT NOT NULL,
			target_ref TEXT NOT NULL,
			preview_json TEXT NOT NULL,
			creator_session_ref TEXT NOT NULL,
			state TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL
		)`,
		`CREATE TABLE approval_attempts (
			id TEXT PRIMARY KEY,
			proposal_id TEXT NOT NULL,
			server_ref TEXT NOT NULL,
			state TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			FOREIGN KEY(proposal_id) REFERENCES approval_proposals(id)
		)`,
		`CREATE TABLE approval_audit (
			id INTEGER PRIMARY KEY,
			proposal_id TEXT NOT NULL,
			attempt_id TEXT,
			event_type TEXT NOT NULL,
			from_state TEXT NOT NULL,
			to_state TEXT NOT NULL,
			actor_session_ref TEXT NOT NULL,
			target_ref TEXT NOT NULL,
			outcome TEXT NOT NULL,
			occurred_at INTEGER NOT NULL
		)`,
		`CREATE INDEX approval_audit_proposal ON approval_audit(proposal_id, id)`,
		`CREATE INDEX approval_attempts_proposal ON approval_attempts(proposal_id, id)`,
	},
	{
		`CREATE TABLE approval_settings (
			key TEXT PRIMARY KEY,
			value INTEGER NOT NULL CHECK(value IN (0, 1)),
			updated_at INTEGER NOT NULL
		)`,
		`INSERT INTO approval_settings(key, value, updated_at) VALUES ('live_actions_enabled', 0, 0)`,
	},
	{
		`CREATE TABLE IF NOT EXISTS family_conversations (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS family_exchanges (
			id INTEGER PRIMARY KEY,
			user_id TEXT NOT NULL,
			conversation TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			question TEXT NOT NULL,
			answer TEXT NOT NULL,
			tools TEXT NOT NULL,
			FOREIGN KEY(conversation) REFERENCES family_conversations(id)
		)`,
		`CREATE INDEX IF NOT EXISTS family_exchanges_user_conversation
			ON family_exchanges(user_id, conversation, created_at)`,
		`CREATE INDEX IF NOT EXISTS family_conversations_user
			ON family_conversations(user_id, updated_at)`,
	},
	{
		`CREATE TABLE approval_rollout_authorization (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			item_id TEXT NOT NULL,
			consumed INTEGER NOT NULL DEFAULT 0 CHECK(consumed IN (0, 1)),
			created_at INTEGER NOT NULL
		)`,
	},
	{
		`CREATE TABLE sonarr_series_add_rollout (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			target_ref TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0, 1)),
			attempt_id TEXT,
			created_at INTEGER NOT NULL,
			FOREIGN KEY(attempt_id) REFERENCES approval_attempts(id)
		)`,
	},
	{
		`ALTER TABLE sonarr_series_add_rollout ADD COLUMN endpoint_ref TEXT NOT NULL DEFAULT ''`,
	},
	{
		`CREATE TABLE sonarr_series_add_defaults (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			endpoint_ref TEXT NOT NULL,
			enabled INTEGER NOT NULL CHECK(enabled IN (0, 1))
		)`,
	},
	{
		// Set only on a series-add dispatch claim; self-declared, not authenticated.
		`ALTER TABLE approval_audit ADD COLUMN requester TEXT NOT NULL DEFAULT ''`,
	},
	{
		`CREATE TABLE household_accounts (
			name TEXT NOT NULL PRIMARY KEY COLLATE NOCASE,
			password_hash TEXT NOT NULL,
			disabled INTEGER NOT NULL DEFAULT 0 CHECK(disabled IN (0, 1)),
			credential_version INTEGER NOT NULL DEFAULT 1 CHECK(credential_version > 0)
		)`,
	},
	{
		`CREATE TABLE household_daily_messages (
			name TEXT NOT NULL COLLATE NOCASE,
			day TEXT NOT NULL,
			message_count INTEGER NOT NULL CHECK(message_count > 0),
			PRIMARY KEY(name, day),
			FOREIGN KEY(name) REFERENCES household_accounts(name)
		)`,
	},
	{
		`CREATE TABLE household_admin_audit (
			id INTEGER PRIMARY KEY,
			actor TEXT NOT NULL,
			action TEXT NOT NULL,
			account_name TEXT NOT NULL,
			occurred_at INTEGER NOT NULL
		)`,
		`CREATE INDEX household_admin_audit_time ON household_admin_audit(occurred_at, id)`,
	},
	{
		// The owner's pause. Unlike the enable flags, startup never clears it.
		`INSERT INTO approval_settings(key, value, updated_at) VALUES ('series_adds_paused', 0, 0)`,
	},
}

func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("state database path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("could not create state directory: %w", err)
	}
	// Acquire the write lock before reading findings inside a write transaction.
	name, query, hasQuery := strings.Cut(path, "?")
	dsn := name + "?_txlock=immediate"
	if hasQuery {
		dsn += "&" + query
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("could not open state database: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		`PRAGMA busy_timeout=10000`,
		`PRAGMA journal_mode=WAL`,
		`PRAGMA secure_delete=ON`,
	} {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("could not initialize state database: %w", err)
		}
	}
	if err := dbmigrate.Apply(context.Background(), db, migrations); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("could not initialize state database: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func validApprovalOutcome(outcome string) bool {
	switch outcome {
	case "proposed", "approved", "rejected", "cancelled", "expired",
		"dispatch_claimed", "accepted", "failed", "unknown",
		"unknown_on_restart", "verified":
		return true
	default:
		return false
	}
}

func boundedApprovalRef(value string) bool {
	return value != "" && len(value) <= 256 && !strings.ContainsAny(value, "\r\n")
}

func validSeriesAddTarget(target string) bool {
	const prefix = "sonarr:tvdb:"
	if !strings.HasPrefix(target, prefix) {
		return false
	}
	id, err := strconv.ParseUint(strings.TrimPrefix(target, prefix), 10, 31)
	return err == nil && id > 0 && target == prefix+strconv.FormatUint(id, 10)
}

func validSeriesEndpointReference(ref string) bool {
	return len(ref) == 64 && strings.Trim(ref, "0123456789abcdef") == ""
}

// CreateProposal persists an exact proposed action and its append-only
// creation audit event in one transaction. It does not enable dispatch.
func (s *Store) CreateProposal(ctx context.Context, proposal ApprovalProposal) error {
	return s.createProposal(ctx, proposal, nil, false)
}

// CreateProposalChecked rechecks the caller's session immediately before commit.
func (s *Store) CreateProposalChecked(ctx context.Context, proposal ApprovalProposal, authorize func() (time.Time, bool)) error {
	if authorize == nil {
		return ErrApprovalSessionExpired
	}
	return s.createProposal(ctx, proposal, authorize, false)
}

// CreateLiveSeriesProposalChecked cannot upgrade a test-only proposal.
func (s *Store) CreateLiveSeriesProposalChecked(ctx context.Context, proposal ApprovalProposal, authorize func() (time.Time, bool)) error {
	if authorize == nil {
		return ErrApprovalSessionExpired
	}
	if proposal.Action != SonarrSeriesAddLiveAction || proposal.ExpiresAt.Sub(proposal.CreatedAt) > 5*time.Minute {
		return fmt.Errorf("invalid live series-add proposal")
	}
	return s.createProposal(ctx, proposal, authorize, true)
}

func (s *Store) createProposal(ctx context.Context, proposal ApprovalProposal, authorize func() (time.Time, bool), liveSeries bool) error {
	if proposal.ID == "" || len(proposal.ID) > 128 ||
		(proposal.Action != EpisodeMetadataRefreshAction && proposal.Action != SonarrSeriesAddAction &&
			!(liveSeries && proposal.Action == SonarrSeriesAddLiveAction)) ||
		((proposal.Action == SonarrSeriesAddAction || proposal.Action == SonarrSeriesAddLiveAction) && !validSeriesAddTarget(proposal.TargetRef)) ||
		!boundedApprovalRef(proposal.TargetRef) ||
		!boundedApprovalRef(proposal.CreatorSessionRef) ||
		!json.Valid([]byte(proposal.PreviewJSON)) ||
		proposal.CreatedAt.IsZero() ||
		!proposal.ExpiresAt.After(proposal.CreatedAt) ||
		proposal.State != approval.Proposed {
		return fmt.Errorf("invalid approval proposal")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin proposal persistence: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_proposals
		(id, action, target_ref, preview_json, creator_session_ref, state, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		proposal.ID, proposal.Action, proposal.TargetRef, proposal.PreviewJSON,
		proposal.CreatorSessionRef, string(proposal.State),
		proposal.CreatedAt.UnixMilli(), proposal.ExpiresAt.UnixMilli()); err != nil {
		return fmt.Errorf("could not save approval proposal: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_audit
		(proposal_id, attempt_id, event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at)
		VALUES (?, '', 'proposal_created', '', ?, ?, ?, 'proposed', ?)`,
		proposal.ID, string(proposal.State), proposal.CreatorSessionRef,
		proposal.TargetRef, proposal.CreatedAt.UnixMilli()); err != nil {
		return fmt.Errorf("could not save proposal audit event: %w", err)
	}
	if authorize != nil {
		now, valid := authorize()
		if !valid {
			return ErrApprovalSessionExpired
		}
		if !now.Before(proposal.ExpiresAt) {
			return approval.ErrExpiredProposal
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit approval proposal: %w", err)
	}
	return nil
}

func (s *Store) GetProposal(ctx context.Context, id string) (ApprovalProposal, error) {
	var proposal ApprovalProposal
	var state string
	var createdAt, expiresAt int64
	err := s.db.QueryRowContext(ctx, `SELECT id, action, target_ref, preview_json,
		creator_session_ref, state, created_at, expires_at
		FROM approval_proposals WHERE id = ?`, id).
		Scan(&proposal.ID, &proposal.Action, &proposal.TargetRef, &proposal.PreviewJSON,
			&proposal.CreatorSessionRef, &state, &createdAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ApprovalProposal{}, ErrProposalNotFound
	}
	if err != nil {
		return ApprovalProposal{}, fmt.Errorf("could not read approval proposal: %w", err)
	}
	proposal.State = approval.State(state)
	proposal.CreatedAt = time.UnixMilli(createdAt)
	proposal.ExpiresAt = time.UnixMilli(expiresAt)
	return proposal, nil
}

// ApprovalAuditEvents returns the append-only application audit trail for a
// proposal. It is read-only; database administrators remain outside this API.
func (s *Store) ApprovalAuditEvents(ctx context.Context, id string) ([]ApprovalAuditEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, proposal_id, attempt_id,
		event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at, requester
		FROM approval_audit WHERE proposal_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("could not read approval audit: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var events []ApprovalAuditEvent
	for rows.Next() {
		var event ApprovalAuditEvent
		var fromState, toState string
		var occurredAt int64
		if err := rows.Scan(&event.ID, &event.ProposalID, &event.AttemptID,
			&event.EventType, &fromState, &toState, &event.ActorSessionRef,
			&event.TargetRef, &event.Outcome, &occurredAt, &event.Requester); err != nil {
			return nil, fmt.Errorf("could not read approval audit event: %w", err)
		}
		event.FromState = approval.State(fromState)
		event.ToState = approval.State(toState)
		event.OccurredAt = time.UnixMilli(occurredAt)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not enumerate approval audit: %w", err)
	}
	return events, nil
}

func (s *Store) LiveActionsEnabled(ctx context.Context) (bool, error) {
	var value int
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM approval_settings
		WHERE key = 'live_actions_enabled'`).Scan(&value); err != nil {
		return false, fmt.Errorf("could not read live-action kill switch: %w", err)
	}
	return value == 1, nil
}

// SetLiveActionsEnabled changes only the isolated live-action gate. Turning it
// off expires pending proposal states and never changes an already claimed
// dispatch outcome; no network operation is performed here.
func (s *Store) SetLiveActionsEnabled(ctx context.Context, enabled bool, now time.Time) error {
	if enabled {
		return fmt.Errorf("live actions require a bound one-attempt authorization")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin kill-switch update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `UPDATE approval_settings SET value = ?, updated_at = ?
		WHERE key = 'live_actions_enabled'`, 0, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("could not update live-action kill switch: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not verify live-action kill switch update: %w", err)
	}
	if changed != 1 {
		return fmt.Errorf("live-action kill switch is missing")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET enabled = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("could not disable series-add rollout: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_defaults SET enabled = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("could not disable default series additions: %w", err)
	}
	if !enabled {
		rows, err := tx.QueryContext(ctx, `SELECT id, target_ref, state FROM approval_proposals
			WHERE state IN (?, ?)`, string(approval.Proposed), string(approval.Approved))
		if err != nil {
			return fmt.Errorf("could not find pending approval proposals: %w", err)
		}
		type pending struct {
			id, targetRef, state string
		}
		var proposals []pending
		for rows.Next() {
			var item pending
			if err := rows.Scan(&item.id, &item.targetRef, &item.state); err != nil {
				_ = rows.Close()
				return fmt.Errorf("could not read pending approval proposal: %w", err)
			}
			proposals = append(proposals, item)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("could not close pending approval proposals: %w", err)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("could not enumerate pending approval proposals: %w", err)
		}
		for _, item := range proposals {
			result, err := tx.ExecContext(ctx, `UPDATE approval_proposals SET state = ? WHERE id = ? AND state = ?`,
				string(approval.Expired), item.id, item.state)
			if err != nil {
				return fmt.Errorf("could not invalidate pending approval: %w", err)
			}
			changed, err := result.RowsAffected()
			if err != nil || changed != 1 {
				return fmt.Errorf("pending approval changed concurrently")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO approval_audit
				(proposal_id, attempt_id, event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at)
				VALUES (?, '', 'kill_switch', ?, ?, 'system', ?, 'expired', ?)`,
				item.id, item.state, string(approval.Expired), item.targetRef, now.UnixMilli()); err != nil {
				return fmt.Errorf("could not save kill-switch audit: %w", err)
			}
		}
	}
	return tx.Commit()
}

// SetSeriesAddsPaused records the owner's kill switch. Pausing also disables
// current authorizations; resuming takes effect at the next start.
func (s *Store) SetSeriesAddsPaused(ctx context.Context, paused bool, now time.Time) error {
	value := 0
	if paused {
		value = 1
	}
	result, err := s.db.ExecContext(ctx, `UPDATE approval_settings SET value = ?, updated_at = ?
		WHERE key = 'series_adds_paused'`, value, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("could not update series-add pause: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("series-add pause setting is missing")
	}
	if !paused {
		return nil
	}
	return s.SetLiveActionsEnabled(ctx, false, now)
}

// SeriesAddsPaused reports whether the owner has paused series additions.
func (s *Store) SeriesAddsPaused(ctx context.Context) (bool, error) {
	var value int
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM approval_settings
		WHERE key = 'series_adds_paused'`).Scan(&value); err != nil {
		return false, fmt.Errorf("could not read series-add pause: %w", err)
	}
	return value == 1, nil
}

// DefaultSeriesAddsEnabled reports whether the configured endpoint may claim additions.
func (s *Store) DefaultSeriesAddsEnabled(ctx context.Context, endpointRef string) (bool, error) {
	if !validSeriesEndpointReference(endpointRef) {
		return false, fmt.Errorf("invalid series endpoint reference")
	}
	paused, err := s.SeriesAddsPaused(ctx)
	if err != nil || paused {
		return false, err
	}
	var enabled bool
	var bound string
	err = s.db.QueryRowContext(ctx, `SELECT endpoint_ref, enabled FROM sonarr_series_add_defaults WHERE id = 1`).Scan(&bound, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("could not check series-add authorization: %w", err)
	}
	return enabled && bound == endpointRef, nil
}

// EnableLiveTarget binds this rollout to one item and at most one claim.
func (s *Store) EnableLiveTarget(ctx context.Context, itemID string, now time.Time) error {
	itemID, err := approval.CanonicalJellyfinID(itemID)
	if err != nil || now.IsZero() {
		return fmt.Errorf("invalid live target authorization")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin live target authorization: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_defaults SET enabled = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("could not disable default series additions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET enabled = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("could not disable series-add rollout: %w", err)
	}
	var existing string
	var consumed int
	err = tx.QueryRowContext(ctx, `SELECT item_id, consumed FROM approval_rollout_authorization WHERE id = 1`).Scan(&existing, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		var attempts int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts`).Scan(&attempts); err != nil {
			return fmt.Errorf("could not check existing dispatch attempts: %w", err)
		}
		if attempts != 0 {
			return fmt.Errorf("existing dispatch attempts require manual review")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO approval_rollout_authorization(id, item_id, consumed, created_at)
			VALUES (1, ?, 0, ?)`, itemID, now.UnixMilli()); err != nil {
			return fmt.Errorf("could not bind live target: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("could not read live target authorization: %w", err)
	} else if existing != itemID || consumed != 0 {
		return fmt.Errorf("live target authorization is different or already consumed")
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_settings SET value = 1, updated_at = ?
		WHERE key = 'live_actions_enabled'`, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("could not enable live target: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("live-action kill switch is missing")
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit live target authorization: %w", err)
	}
	return nil
}

// EnableLiveSeriesTarget binds one rollout to an exact TVDB ID and endpoint.
func (s *Store) EnableLiveSeriesTarget(ctx context.Context, tvdbID int, endpointRef string, now time.Time) error {
	target := fmt.Sprintf("sonarr:tvdb:%d", tvdbID)
	if !validSeriesAddTarget(target) || !validSeriesEndpointReference(endpointRef) || now.IsZero() {
		return fmt.Errorf("invalid live series-add authorization")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin series-add authorization: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_defaults SET enabled = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("could not disable default series additions: %w", err)
	}
	var previous int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts WHERE server_ref = ?`,
		sonarrSeriesAttemptScope).Scan(&previous); err != nil {
		return fmt.Errorf("could not check previous series-add attempts: %w", err)
	}
	if previous != 0 {
		return fmt.Errorf("previous series-add attempts require manual review")
	}
	var oldTarget, oldEndpoint string
	var attempt sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT target_ref, endpoint_ref, attempt_id FROM sonarr_series_add_rollout WHERE id = 1`).
		Scan(&oldTarget, &oldEndpoint, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sonarr_series_add_rollout
			(id, target_ref, endpoint_ref, enabled, created_at) VALUES (1, ?, ?, 1, ?)`,
			target, endpointRef, now.UnixMilli()); err != nil {
			return fmt.Errorf("could not bind series-add authorization: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("could not read series-add authorization: %w", err)
	} else {
		if oldTarget != target || oldEndpoint != endpointRef || attempt.Valid {
			return fmt.Errorf("series-add authorization is different or consumed")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET enabled = 1 WHERE id = 1`); err != nil {
			return fmt.Errorf("could not enable series-add authorization: %w", err)
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_settings SET value = 1, updated_at = ?
		WHERE key = 'live_actions_enabled'`, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("could not enable live-action gate: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("live-action kill switch is missing")
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit series-add authorization: %w", err)
	}
	return nil
}

// EnableDefaultSeriesAdds enables confirmed additions on one bound endpoint.
func (s *Store) EnableDefaultSeriesAdds(ctx context.Context, endpointRef string) error {
	if !validSeriesEndpointReference(endpointRef) {
		return fmt.Errorf("invalid series-add endpoint reference")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin series-add authorization: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var oldEndpoint string
	err = tx.QueryRowContext(ctx, `SELECT endpoint_ref FROM sonarr_series_add_rollout WHERE id = 1`).Scan(&oldEndpoint)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("could not check previous series endpoint: %w", err)
	}
	if err == nil && oldEndpoint != endpointRef {
		return fmt.Errorf("previous series authorization is bound to a different endpoint")
	}
	err = tx.QueryRowContext(ctx, `SELECT endpoint_ref FROM sonarr_series_add_defaults WHERE id = 1`).Scan(&oldEndpoint)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO sonarr_series_add_defaults(id, endpoint_ref, enabled) VALUES (1, ?, 1)`, endpointRef)
	} else if err == nil {
		if oldEndpoint != endpointRef {
			return fmt.Errorf("series additions are bound to a different endpoint")
		}
		_, err = tx.ExecContext(ctx, `UPDATE sonarr_series_add_defaults SET enabled = 1 WHERE id = 1`)
	}
	if err != nil {
		return fmt.Errorf("could not enable series additions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET enabled = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("could not disable previous series rollout: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_settings SET value = 0 WHERE key = 'live_actions_enabled'`)
	if err != nil {
		return fmt.Errorf("could not disable other live actions: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("live-action kill switch is missing")
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit series-add authorization: %w", err)
	}
	return nil
}

// TransitionProposal validates the lifecycle edge and evidence, then updates
// current state and appends an audit event atomically.
func (s *Store) TransitionProposal(ctx context.Context, id, attemptID string, to approval.State,
	actorSessionRef, outcome string, evidence approval.Evidence, now time.Time) error {
	return s.transitionProposal(ctx, id, attemptID, to, actorSessionRef, outcome, evidence, now, nil)
}

// TransitionProposalChecked rechecks the caller's session immediately before commit.
func (s *Store) TransitionProposalChecked(ctx context.Context, id, attemptID string, to approval.State,
	actorSessionRef, outcome string, evidence approval.Evidence, now time.Time, authorize func() (time.Time, bool)) error {
	if authorize == nil {
		return ErrApprovalSessionExpired
	}
	return s.transitionProposal(ctx, id, attemptID, to, actorSessionRef, outcome, evidence, now, authorize)
}

func (s *Store) transitionProposal(ctx context.Context, id, attemptID string, to approval.State,
	actorSessionRef, outcome string, evidence approval.Evidence, now time.Time, authorize func() (time.Time, bool)) error {
	if !boundedApprovalRef(actorSessionRef) || !validApprovalOutcome(outcome) {
		return fmt.Errorf("invalid approval transition")
	}
	if to == approval.Dispatching {
		return fmt.Errorf("dispatch requires an atomic claim")
	}
	if attemptID != "" && !boundedApprovalRef(attemptID) {
		return fmt.Errorf("invalid approval attempt")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin approval transition: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var state, targetRef, creator string
	var expiresAt int64
	if err := tx.QueryRowContext(ctx, `SELECT state, target_ref, creator_session_ref, expires_at
		FROM approval_proposals WHERE id = ?`, id).Scan(&state, &targetRef, &creator, &expiresAt); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("approval proposal not found")
	} else if err != nil {
		return fmt.Errorf("could not read approval proposal: %w", err)
	}
	from := approval.State(state)
	if from == approval.Dispatching || from == approval.Accepted || from == approval.Unknown {
		if attemptID == "" {
			return fmt.Errorf("dispatch outcome requires its attempt")
		}
	} else if attemptID != "" {
		return fmt.Errorf("attempt is not valid for this approval transition")
	}
	if (to == approval.Approved || to == approval.Rejected || to == approval.Cancelled) && actorSessionRef != creator {
		return fmt.Errorf("proposal change requires the creator session")
	}
	evidence.Unexpired = now.Before(time.UnixMilli(expiresAt))
	if err := approval.ValidateEvidence(from, to, evidence); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_proposals SET state = ? WHERE id = ? AND state = ?`,
		string(to), id, state)
	if err != nil {
		return fmt.Errorf("could not update approval proposal: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return fmt.Errorf("approval proposal changed concurrently")
	}
	if attemptID != "" {
		attemptResult, err := tx.ExecContext(ctx, `UPDATE approval_attempts SET state = ?
			WHERE id = ? AND proposal_id = ? AND state = ?`, string(to), attemptID, id, state)
		if err != nil {
			return fmt.Errorf("could not update dispatch attempt: %w", err)
		}
		attemptChanged, err := attemptResult.RowsAffected()
		if err != nil || attemptChanged != 1 {
			return fmt.Errorf("approval attempt changed concurrently")
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_audit
		(proposal_id, attempt_id, event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at)
		VALUES (?, ?, 'proposal_transition', ?, ?, ?, ?, ?, ?)`,
		id, attemptID, state, string(to), actorSessionRef, targetRef, outcome, now.UnixMilli()); err != nil {
		return fmt.Errorf("could not save approval transition audit: %w", err)
	}
	if authorize != nil {
		finalNow, valid := authorize()
		if !valid {
			return ErrApprovalSessionExpired
		}
		if to == approval.Approved && !finalNow.Before(time.UnixMilli(expiresAt)) {
			return approval.ErrExpiredProposal
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit approval transition: %w", err)
	}
	return nil
}

// ClaimDispatch atomically moves an approved proposal to dispatching and
// creates the attempt and audit record. No network operation belongs here.
func (s *Store) ClaimDispatch(ctx context.Context, id, attemptID,
	actorSessionRef string, evidence approval.Evidence, authorize func() (time.Time, bool)) error {
	if !boundedApprovalRef(attemptID) || !boundedApprovalRef(actorSessionRef) || authorize == nil {
		return fmt.Errorf("invalid dispatch claim")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin dispatch claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now, valid := authorize()
	if !valid {
		return fmt.Errorf("dispatch session is no longer authorized")
	}
	var liveEnabled int
	if err := tx.QueryRowContext(ctx, `SELECT value FROM approval_settings
		WHERE key = 'live_actions_enabled'`).Scan(&liveEnabled); err != nil {
		return fmt.Errorf("could not read live-action kill switch: %w", err)
	}
	if liveEnabled != 1 {
		return fmt.Errorf("live actions are disabled")
	}
	var activeSeries int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sonarr_series_add_rollout WHERE id = 1 AND enabled = 1`).Scan(&activeSeries); err != nil {
		return fmt.Errorf("could not check series-add rollout: %w", err)
	}
	if activeSeries != 0 {
		return fmt.Errorf("series-add rollout is active")
	}
	var action, targetRef, creator string
	var expiresAt int64
	if err := tx.QueryRowContext(ctx, `SELECT action, target_ref, creator_session_ref, expires_at FROM approval_proposals
		WHERE id = ? AND state = ?`, id, string(approval.Approved)).
		Scan(&action, &targetRef, &creator, &expiresAt); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("approval proposal is not approved")
	} else if err != nil {
		return fmt.Errorf("could not read approval proposal: %w", err)
	}
	if action != EpisodeMetadataRefreshAction {
		return fmt.Errorf("unsupported dispatch action")
	}
	if creator != actorSessionRef {
		return fmt.Errorf("dispatch requires the approving session")
	}
	serverRef, itemID, err := approval.EpisodeTargetReferences(targetRef)
	if err != nil {
		return fmt.Errorf("invalid dispatch target")
	}
	var authorizedItem string
	var consumed int
	if err := tx.QueryRowContext(ctx, `SELECT item_id, consumed FROM approval_rollout_authorization WHERE id = 1`).
		Scan(&authorizedItem, &consumed); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("live target authorization is missing")
	} else if err != nil {
		return fmt.Errorf("could not read live target authorization: %w", err)
	}
	if authorizedItem != itemID || consumed != 0 {
		return fmt.Errorf("live target authorization is different or already consumed")
	}
	// Older attempts used the full episode reference as their server reference.
	serverMatch := `(lower(replace(server_ref, '-', '')) = ? OR
		lower(replace(server_ref, '-', '')) LIKE ? || ':episode:%')`
	var inFlight int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts WHERE `+serverMatch+`
		AND state IN (?, ?, ?)`,
		serverRef, serverRef, string(approval.Dispatching), string(approval.Accepted), string(approval.Unknown)).
		Scan(&inFlight); err != nil {
		return fmt.Errorf("could not check dispatch concurrency: %w", err)
	}
	if inFlight != 0 {
		return fmt.Errorf("dispatch already in flight for server")
	}
	var recent int
	cutoff := now.Add(-10 * time.Minute).UnixMilli()
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts WHERE `+serverMatch+`
		AND created_at >= ?`, serverRef, serverRef, cutoff).Scan(&recent); err != nil {
		return fmt.Errorf("could not check dispatch rate limit: %w", err)
	}
	if recent != 0 {
		return fmt.Errorf("dispatch rate limit exceeded for server")
	}
	var previous int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts`).Scan(&previous); err != nil {
		return fmt.Errorf("could not check prior dispatch attempts: %w", err)
	}
	if previous != 0 {
		return fmt.Errorf("previous dispatch attempts require manual review")
	}
	now, valid = authorize()
	if !valid {
		return fmt.Errorf("dispatch session is no longer authorized")
	}
	evidence.Unexpired = now.Before(time.UnixMilli(expiresAt))
	if err := approval.ValidateEvidence(approval.Approved, approval.Dispatching, evidence); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_proposals SET state = ? WHERE id = ? AND state = ?`,
		string(approval.Dispatching), id, string(approval.Approved))
	if err != nil {
		return fmt.Errorf("could not claim approval proposal: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return fmt.Errorf("approval proposal changed concurrently")
	}
	result, err = tx.ExecContext(ctx, `UPDATE approval_rollout_authorization SET consumed = 1
		WHERE id = 1 AND item_id = ? AND consumed = 0`, itemID)
	if err != nil {
		return fmt.Errorf("could not consume live target authorization: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("live target authorization changed concurrently")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_attempts
		(id, proposal_id, server_ref, state, created_at) VALUES (?, ?, ?, ?, ?)`,
		attemptID, id, serverRef, string(approval.Dispatching), now.UnixMilli()); err != nil {
		return fmt.Errorf("could not persist dispatch attempt: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_audit
		(proposal_id, attempt_id, event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at)
		VALUES (?, ?, 'dispatch_claim', ?, ?, ?, ?, 'dispatch_claimed', ?)`,
		id, attemptID, string(approval.Approved), string(approval.Dispatching),
		actorSessionRef, targetRef, now.UnixMilli()); err != nil {
		return fmt.Errorf("could not save dispatch claim audit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit dispatch claim: %w", err)
	}
	return nil
}

// ClaimSeriesAdd atomically consumes the one-attempt series rollout.
func (s *Store) ClaimSeriesAdd(ctx context.Context, id, attemptID, actorSessionRef, endpointRef string,
	evidence approval.Evidence, authorize func() (time.Time, bool), requester string) error {
	if !validSeriesEndpointReference(endpointRef) {
		return fmt.Errorf("invalid series-add endpoint reference")
	}
	return s.claimSeriesAddMode(ctx, id, attemptID, actorSessionRef, endpointRef, evidence, authorize, false, 0, requester, nil)
}

// SeriesAddAuditWatermark identifies events recorded before a fresh Sonarr check.
func (s *Store) SeriesAddAuditWatermark(ctx context.Context) (int64, error) {
	var watermark int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM approval_audit`).Scan(&watermark); err != nil {
		return 0, fmt.Errorf("could not read series-add audit watermark: %w", err)
	}
	return watermark, nil
}

// ClaimDefaultSeriesAdd allows successive targets while retaining durable attempt barriers.
func (s *Store) ClaimDefaultSeriesAdd(ctx context.Context, id, attemptID, actorSessionRef, endpointRef string,
	evidence approval.Evidence, authorize func() (time.Time, bool), auditBeforeCheck int64, requester string) error {
	if !validSeriesEndpointReference(endpointRef) || auditBeforeCheck < 0 {
		return fmt.Errorf("invalid series-add endpoint reference")
	}
	return s.claimSeriesAddMode(ctx, id, attemptID, actorSessionRef, endpointRef, evidence, authorize, true, auditBeforeCheck, requester, nil)
}

// ClaimDefaultHouseholdSeriesAdd also checks the account inside the dispatch
// transaction, so a committed disable or password reset invalidates the claim.
func (s *Store) ClaimDefaultHouseholdSeriesAdd(ctx context.Context, id, attemptID, actorSessionRef, endpointRef string,
	evidence approval.Evidence, authorize func() (time.Time, bool), auditBeforeCheck int64, requester string, principal HouseholdActionPrincipal) error {
	if !validSeriesEndpointReference(endpointRef) || auditBeforeCheck < 0 ||
		!validAccountName(principal.Name) || principal.CredentialVersion <= 0 || requester == "" {
		return fmt.Errorf("invalid household series-add claim")
	}
	return s.claimSeriesAddMode(ctx, id, attemptID, actorSessionRef, endpointRef, evidence, authorize, true, auditBeforeCheck, requester, &principal)
}

func (s *Store) claimSeriesAddMode(ctx context.Context, id, attemptID, actorSessionRef, endpointRef string,
	evidence approval.Evidence, authorize func() (time.Time, bool), general bool, auditBeforeCheck int64, requester string, principal *HouseholdActionPrincipal) error {
	if !boundedApprovalRef(attemptID) || !boundedApprovalRef(actorSessionRef) || authorize == nil ||
		(requester != "" && !boundedApprovalRef(requester)) {
		return fmt.Errorf("invalid series-add claim")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin series-add claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if principal != nil {
		var disabled bool
		var version int64
		var canonical string
		err := tx.QueryRowContext(ctx, `SELECT name, disabled, credential_version FROM household_accounts WHERE name = ?`, principal.Name).Scan(&canonical, &disabled, &version)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (canonical != principal.Name || disabled || version != principal.CredentialVersion)) {
			return ErrApprovalSessionExpired
		}
		if err != nil {
			return fmt.Errorf("could not verify household account: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT name FROM household_accounts`)
		if err != nil {
			return fmt.Errorf("could not verify household requester: %w", err)
		}
		var names []string
		for rows.Next() {
			var other string
			if err := rows.Scan(&other); err != nil {
				_ = rows.Close()
				return fmt.Errorf("could not verify household requester: %w", err)
			}
			names = append(names, other)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("could not verify household requester: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("could not finish household requester check: %w", err)
		}
		label, err := household.UniqueRequesterLabel(canonical, names)
		if err != nil {
			return fmt.Errorf("could not verify household requester: %w", err)
		}
		if label != requester {
			return fmt.Errorf("requester does not match the household account")
		}
	}
	now, valid := authorize()
	if !valid {
		return ErrApprovalSessionExpired
	}
	var paused int
	if err := tx.QueryRowContext(ctx, `SELECT value FROM approval_settings WHERE key = 'series_adds_paused'`).Scan(&paused); err != nil {
		return fmt.Errorf("could not read series-add pause: %w", err)
	}
	if paused != 0 {
		return fmt.Errorf("series additions are paused")
	}
	var action, target, creator string
	var createdAt, expiresAt int64
	if err := tx.QueryRowContext(ctx, `SELECT action, target_ref, creator_session_ref, created_at, expires_at
		FROM approval_proposals WHERE id = ? AND state = ?`, id, string(approval.Approved)).
		Scan(&action, &target, &creator, &createdAt, &expiresAt); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("series-add proposal is not approved")
	} else if err != nil {
		return fmt.Errorf("could not read series-add proposal: %w", err)
	}
	if action != SonarrSeriesAddLiveAction || !validSeriesAddTarget(target) {
		return fmt.Errorf("unsupported series-add proposal")
	}
	if creator != actorSessionRef {
		return fmt.Errorf("series-add claim requires the approving session")
	}
	if now.IsZero() || now.Before(time.UnixMilli(createdAt)) {
		return fmt.Errorf("invalid series-add claim time")
	}
	if general {
		var authorizedEndpoint string
		var enabled int
		if err := tx.QueryRowContext(ctx, `SELECT endpoint_ref, enabled FROM sonarr_series_add_defaults WHERE id = 1`).
			Scan(&authorizedEndpoint, &enabled); err != nil {
			return fmt.Errorf("could not read default series authorization: %w", err)
		}
		if enabled != 1 || authorizedEndpoint != endpointRef {
			return fmt.Errorf("series additions are disabled or bound to another endpoint")
		}
		var previous int
		// A settled same-target attempt must predate the fresh Sonarr check, not merely this claim.
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts a
			JOIN approval_proposals p ON p.id = a.proposal_id
			WHERE p.action = ? AND (a.state IN (?, ?) OR (p.target_ref = ? AND
				(a.state NOT IN (?, ?, ?) OR NOT EXISTS (
					SELECT 1 FROM approval_audit e WHERE e.attempt_id = a.id
					AND e.to_state = a.state AND e.id <= ?
				))))`,
			SonarrSeriesAddLiveAction, string(approval.Dispatching), string(approval.Unknown),
			target, string(approval.Accepted), string(approval.Verified), string(approval.Failed), auditBeforeCheck).Scan(&previous); err != nil {
			return fmt.Errorf("could not check previous series-add attempts: %w", err)
		}
		if previous != 0 {
			return fmt.Errorf("series already attempted or another outcome needs review")
		}
	} else {
		var authorizedTarget, authorizedEndpoint string
		var enabled int
		var claimed sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT target_ref, endpoint_ref, enabled, attempt_id
			FROM sonarr_series_add_rollout WHERE id = 1`).Scan(&authorizedTarget, &authorizedEndpoint, &enabled, &claimed); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("series-add rollout authorization is missing")
		} else if err != nil {
			return fmt.Errorf("could not read series-add rollout authorization: %w", err)
		}
		if enabled != 1 || authorizedTarget != target || authorizedEndpoint != endpointRef || claimed.Valid {
			return fmt.Errorf("series-add rollout is disabled, different, or consumed")
		}
		var liveEnabled int
		if err := tx.QueryRowContext(ctx, `SELECT value FROM approval_settings WHERE key = 'live_actions_enabled'`).Scan(&liveEnabled); err != nil {
			return fmt.Errorf("could not read live-action kill switch: %w", err)
		}
		if liveEnabled != 1 {
			return fmt.Errorf("live actions are disabled")
		}
		var previous int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_attempts WHERE server_ref = ?`,
			sonarrSeriesAttemptScope).Scan(&previous); err != nil {
			return fmt.Errorf("could not check previous series-add attempts: %w", err)
		}
		if previous != 0 {
			return fmt.Errorf("previous series-add attempts require manual review")
		}
	}
	evidence.Unexpired = now.Before(time.UnixMilli(expiresAt))
	if err := approval.ValidateEvidence(approval.Approved, approval.Dispatching, evidence); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_proposals SET state = ? WHERE id = ? AND state = ?`,
		string(approval.Dispatching), id, string(approval.Approved))
	if err != nil {
		return fmt.Errorf("could not claim series-add proposal: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("series-add proposal changed concurrently")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_attempts
		(id, proposal_id, server_ref, state, created_at) VALUES (?, ?, ?, ?, ?)`,
		attemptID, id, sonarrSeriesAttemptScope, string(approval.Dispatching), now.UnixMilli()); err != nil {
		return fmt.Errorf("could not persist series-add attempt: %w", err)
	}
	if !general {
		result, err = tx.ExecContext(ctx, `UPDATE sonarr_series_add_rollout SET attempt_id = ?
			WHERE id = 1 AND target_ref = ? AND endpoint_ref = ? AND enabled = 1 AND attempt_id IS NULL`, attemptID, target, endpointRef)
		if err != nil {
			return fmt.Errorf("could not consume series-add authorization: %w", err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			return fmt.Errorf("series-add authorization changed concurrently")
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_audit
		(proposal_id, attempt_id, event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at, requester)
		VALUES (?, ?, 'dispatch_claim', ?, ?, ?, ?, 'dispatch_claimed', ?, ?)`,
		id, attemptID, string(approval.Approved), string(approval.Dispatching), actorSessionRef, target, now.UnixMilli(), requester); err != nil {
		return fmt.Errorf("could not save series-add claim audit: %w", err)
	}
	finalNow, valid := authorize()
	if !valid {
		return ErrApprovalSessionExpired
	}
	if finalNow.Before(now) {
		return fmt.Errorf("invalid series-add claim time")
	}
	if !finalNow.Before(time.UnixMilli(expiresAt)) {
		return approval.ErrExpiredProposal
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit series-add claim: %w", err)
	}
	return nil
}

// RecoverDispatching conservatively marks every persisted dispatch attempt as
// unknown. Call only when no other process can still be dispatching; it never
// resends or automatically reconciles.
func (s *Store) RecoverDispatching(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin dispatch recovery: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT a.id, a.proposal_id, p.target_ref
		FROM approval_attempts a JOIN approval_proposals p ON p.id = a.proposal_id
		WHERE a.state = ? AND p.state = ?`,
		string(approval.Dispatching), string(approval.Dispatching))
	if err != nil {
		return fmt.Errorf("could not find interrupted dispatches: %w", err)
	}
	type interrupted struct {
		attemptID  string
		proposalID string
		targetRef  string
	}
	var attempts []interrupted
	for rows.Next() {
		var item interrupted
		if err := rows.Scan(&item.attemptID, &item.proposalID, &item.targetRef); err != nil {
			_ = rows.Close()
			return fmt.Errorf("could not read interrupted dispatch: %w", err)
		}
		attempts = append(attempts, item)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("could not close interrupted dispatches: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("could not enumerate interrupted dispatches: %w", err)
	}
	for _, item := range attempts {
		if _, err := tx.ExecContext(ctx, `UPDATE approval_attempts SET state = ? WHERE id = ? AND state = ?`,
			string(approval.Unknown), item.attemptID, string(approval.Dispatching)); err != nil {
			return fmt.Errorf("could not mark dispatch attempt unknown: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approval_proposals SET state = ? WHERE id = ? AND state = ?`,
			string(approval.Unknown), item.proposalID, string(approval.Dispatching)); err != nil {
			return fmt.Errorf("could not mark proposal unknown: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO approval_audit
			(proposal_id, attempt_id, event_type, from_state, to_state, actor_session_ref, target_ref, outcome, occurred_at)
			VALUES (?, ?, 'startup_recovery', ?, ?, 'system', ?, 'unknown_on_restart', ?)`,
			item.proposalID, item.attemptID, string(approval.Dispatching),
			string(approval.Unknown), item.targetRef, now.UnixMilli()); err != nil {
			return fmt.Errorf("could not save startup recovery audit: %w", err)
		}
	}
	return tx.Commit()
}

// Since records a progress sample and returns when the value last changed. The timer
// restarts when samples are further apart than maxGap, since progress was not observed.
func (s *Store) Since(ctx context.Context, key, value string, now time.Time, maxGap time.Duration) (time.Time, error) {
	var previous string
	var since, seen int64
	err := s.db.QueryRowContext(ctx, `SELECT value, since, seen FROM progress WHERE key = ?`, key).Scan(&previous, &since, &seen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("could not read progress: %w", err)
	}
	if err != nil || previous != value || (maxGap > 0 && now.Sub(time.UnixMilli(seen)) > maxGap) {
		since = now.UnixMilli()
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO progress(key, value, since, seen) VALUES(?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, since = excluded.since, seen = excluded.seen`,
		key, value, since, now.UnixMilli()); err != nil {
		return time.Time{}, fmt.Errorf("could not save progress: %w", err)
	}
	return time.UnixMilli(since), nil
}

// Apply records current findings and resolves open findings from completed scopes
// that are no longer present.
func (s *Store) Apply(ctx context.Context, findings []finding.Finding, completed []string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not update findings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current := make(map[string]bool, len(findings))
	for _, f := range findings {
		current[f.DedupeKey] = true
		if err := upsert(ctx, tx, f, now.UnixMilli()); err != nil {
			return fmt.Errorf("could not save finding: %w", err)
		}
	}
	for _, scope := range completed {
		if err := resolve(ctx, tx, scope, current, now.UnixMilli()); err != nil {
			return fmt.Errorf("could not resolve findings: %w", err)
		}
	}
	for _, statement := range []struct {
		query  string
		cutoff time.Duration
	}{
		{`DELETE FROM findings WHERE resolved_at IS NOT NULL AND resolved_at < ?`, resolvedRetention},
		{`DELETE FROM runs WHERE finished_at < ?`, runRetention},
		{`DELETE FROM progress WHERE seen < ?`, progressRetention},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, now.Add(-statement.cutoff).UnixMilli()); err != nil {
			return fmt.Errorf("could not prune state: %w", err)
		}
	}
	return tx.Commit()
}

func upsert(ctx context.Context, tx *sql.Tx, f finding.Finding, now int64) error {
	var severity string
	var resolved sql.NullInt64
	var resolveNotified bool
	err := tx.QueryRowContext(ctx, `SELECT severity, resolved_at, resolve_notified FROM findings WHERE dedupe_key = ?`, f.DedupeKey).
		Scan(&severity, &resolved, &resolveNotified)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && resolved.Valid && resolveNotified) {
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO findings(dedupe_key, scope, source, severity, title, detail, first_seen, last_seen)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, f.DedupeKey, f.Scope, f.Source, string(f.Severity), f.Title, f.Detail, now, now)
		return err
	}
	if err != nil {
		return err
	}
	// A finding that returns before its resolution was announced stays the same alert.
	escalated := finding.Severity(severity) != finding.Critical && f.Severity == finding.Critical
	_, err = tx.ExecContext(ctx, `UPDATE findings SET source = ?, severity = ?, title = ?, detail = ?, last_seen = ?,
		escalated = MAX(escalated, ?), resolved_at = NULL, resolve_notified = 0 WHERE dedupe_key = ?`,
		f.Source, string(f.Severity), f.Title, f.Detail, now, escalated, f.DedupeKey)
	return err
}

func resolve(ctx context.Context, tx *sql.Tx, scope string, current map[string]bool, now int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT dedupe_key FROM findings WHERE scope = ? AND resolved_at IS NULL`, scope)
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			_ = rows.Close()
			return err
		}
		if !current[key] {
			gone = append(gone, key)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range gone {
		// Findings that were never announced need no resolution message.
		if _, err := tx.ExecContext(ctx, `DELETE FROM findings WHERE dedupe_key = ? AND notified_at IS NULL`, key); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE findings SET resolved_at = ?, resolve_notified = 0 WHERE dedupe_key = ?`, now, key); err != nil {
			return err
		}
	}
	return nil
}

type EventKind string

const (
	New      EventKind = "new"
	Reminder EventKind = "reminder"
	Resolved EventKind = "resolved"
)

type Event struct {
	Kind    EventKind
	Finding finding.Finding
}

type FindingCount struct {
	Severity finding.Severity
	Scope    string
	Count    int64
}

// ActiveCounts returns counts for all unresolved findings, including scopes
// that were incomplete in the latest monitor run.
func (s *Store) ActiveCounts(ctx context.Context) ([]FindingCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT severity, scope, COUNT(*) FROM findings WHERE resolved_at IS NULL GROUP BY severity, scope`)
	if err != nil {
		return nil, fmt.Errorf("could not count active findings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var counts []FindingCount
	for rows.Next() {
		var count FindingCount
		if err := rows.Scan(&count.Severity, &count.Scope, &count.Count); err != nil {
			return nil, fmt.Errorf("could not count active findings: %w", err)
		}
		counts = append(counts, count)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not count active findings: %w", err)
	}
	return counts, nil
}

// Pending returns notifications that have not been delivered yet.
func (s *Store) Pending(ctx context.Context, now time.Time, remindAfter time.Duration) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT dedupe_key, scope, source, severity, title, detail, first_seen, last_seen,
		notified_at, escalated, resolved_at, resolve_notified FROM findings ORDER BY severity, first_seen, dedupe_key`)
	if err != nil {
		return nil, fmt.Errorf("could not read findings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var events []Event
	for rows.Next() {
		var f finding.Finding
		var severity string
		var first, last int64
		var notified, resolved sql.NullInt64
		var escalated, resolveNotified bool
		if err := rows.Scan(&f.DedupeKey, &f.Scope, &f.Source, &severity, &f.Title, &f.Detail, &first, &last,
			&notified, &escalated, &resolved, &resolveNotified); err != nil {
			return nil, fmt.Errorf("could not read findings: %w", err)
		}
		f.Severity, f.FirstSeen, f.LastSeen = finding.Severity(severity), time.UnixMilli(first), time.UnixMilli(last)
		switch {
		case resolved.Valid:
			if !resolveNotified {
				events = append(events, Event{Resolved, f})
			}
		case !notified.Valid || escalated:
			events = append(events, Event{New, f})
		case now.Sub(time.UnixMilli(notified.Int64)) >= remindAfter:
			events = append(events, Event{Reminder, f})
		}
	}
	return events, rows.Err()
}

// MarkNotified records successful delivery of the events.
func (s *Store) MarkNotified(ctx context.Context, events []Event, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not record notifications: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, e := range events {
		query := `UPDATE findings SET notified_at = ?, escalated = 0 WHERE dedupe_key = ? AND resolved_at IS NULL`
		args := []any{now.UnixMilli(), e.Finding.DedupeKey}
		if e.Kind == Resolved {
			query = `UPDATE findings SET resolve_notified = 1 WHERE dedupe_key = ? AND resolved_at IS NOT NULL`
			args = args[1:]
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("could not record notifications: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) RecordRun(ctx context.Context, runID string, started, finished time.Time, findings int, status obs.Status, checkErrors []string) error {
	encoded, err := json.Marshal(checkErrors)
	if err != nil {
		return fmt.Errorf("could not encode run errors: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO runs(run_id, started_at, finished_at, findings, status, errors) VALUES(?, ?, ?, ?, ?, ?)`,
		runID, started.UnixMilli(), finished.UnixMilli(), findings, string(status), string(encoded)); err != nil {
		return fmt.Errorf("could not record run: %w", err)
	}
	return nil
}

// SaveExchange stores one chat turn. Callers must redact secrets first.
func (s *Store) SaveExchange(ctx context.Context, conversation, question, answer, tools string, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO exchanges(conversation, created_at, question, answer, tools) VALUES(?, ?, ?, ?, ?)`,
		conversation, now.UnixMilli(), question, answer, tools); err != nil {
		return fmt.Errorf("could not save chat history: %w", err)
	}
	return nil
}

// PurgeHistory deletes chat turns older than the retention period. Zero days deletes everything.
func (s *Store) PurgeHistory(ctx context.Context, now time.Time, days int) error {
	cutoff := now.AddDate(0, 0, -days).UnixMilli()
	if days == 0 {
		cutoff = 1<<63 - 1
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM exchanges WHERE created_at <= ?`, cutoff); err != nil {
		return fmt.Errorf("could not purge chat history: %w", err)
	}
	return nil
}

func validFamilyIdentity(value string) bool {
	return value != "" && len(value) <= 128 && !strings.ContainsAny(value, "\r\n")
}

// SaveFamilyExchange stores a family turn only under an explicit user and conversation.
// The caller must redact service/model secrets before persistence.
func (s *Store) SaveFamilyExchange(ctx context.Context, userID, conversation, question, answer, tools string, now time.Time) error {
	if !validFamilyIdentity(userID) || !validFamilyIdentity(conversation) {
		return fmt.Errorf("invalid family conversation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin family chat persistence: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	millis := now.UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO family_conversations(id, user_id, created_at, updated_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET updated_at=excluded.updated_at
		WHERE family_conversations.user_id=excluded.user_id`,
		conversation, userID, millis, millis); err != nil {
		return fmt.Errorf("could not save family conversation: %w", err)
	}
	var owner string
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM family_conversations WHERE id=?`, conversation).Scan(&owner); err != nil {
		return fmt.Errorf("could not verify family conversation")
	}
	if owner != userID {
		return fmt.Errorf("family conversation belongs to another user")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO family_exchanges
		(user_id, conversation, created_at, question, answer, tools) VALUES (?, ?, ?, ?, ?, ?)`,
		userID, conversation, millis, question, answer, tools); err != nil {
		return fmt.Errorf("could not save family chat history: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit family chat persistence: %w", err)
	}
	return nil
}

// FamilyHistory returns the most recent exchanges belonging to one user.
func (s *Store) FamilyHistory(ctx context.Context, userID string) ([]FamilyExchange, error) {
	if !validFamilyIdentity(userID) {
		return nil, fmt.Errorf("invalid family identity")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT question, answer FROM (
		SELECT id, question, answer FROM family_exchanges WHERE user_id=? ORDER BY id DESC LIMIT 100
	) ORDER BY id`, userID)
	if err != nil {
		return nil, fmt.Errorf("could not read family chat history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	exchanges := []FamilyExchange{}
	for rows.Next() {
		var exchange FamilyExchange
		if err := rows.Scan(&exchange.Question, &exchange.Answer); err != nil {
			return nil, fmt.Errorf("could not read family chat history: %w", err)
		}
		exchanges = append(exchanges, exchange)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not read family chat history: %w", err)
	}
	return exchanges, nil
}

// DeleteFamilyConversation deletes one user's conversation and all of its exchanges.
func (s *Store) DeleteFamilyConversation(ctx context.Context, userID, conversation string) error {
	if !validFamilyIdentity(userID) || !validFamilyIdentity(conversation) {
		return fmt.Errorf("invalid family conversation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin family chat deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `DELETE FROM family_exchanges WHERE user_id=? AND conversation=?`, userID, conversation)
	if err != nil {
		return fmt.Errorf("could not delete family chat history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM family_conversations WHERE id=? AND user_id=?`, conversation, userID); err != nil {
		return fmt.Errorf("could not delete family conversation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit family chat deletion: %w", err)
	}
	return nil
}

// DeleteFamilyHistory deletes all conversations and exchanges owned by a user.
func (s *Store) DeleteFamilyHistory(ctx context.Context, userID string) error {
	if !validFamilyIdentity(userID) {
		return fmt.Errorf("invalid family identity")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin family history deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM family_exchanges WHERE user_id=?`, userID); err != nil {
		return fmt.Errorf("could not delete family chat history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM family_conversations WHERE user_id=?`, userID); err != nil {
		return fmt.Errorf("could not delete family conversations: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit family history deletion: %w", err)
	}
	return nil
}

// PurgeFamilyHistory deletes family exchanges older than the retention period.
func (s *Store) PurgeFamilyHistory(ctx context.Context, now time.Time, days int) error {
	cutoff := now.AddDate(0, 0, -days).UnixMilli()
	if days == 0 {
		cutoff = 1<<63 - 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin family history purge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM family_exchanges WHERE created_at<=?`, cutoff); err != nil {
		return fmt.Errorf("could not purge family chat history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM family_conversations
		WHERE NOT EXISTS (SELECT 1 FROM family_exchanges WHERE family_exchanges.conversation=family_conversations.id)`,
	); err != nil {
		return fmt.Errorf("could not purge family conversations: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit family history purge: %w", err)
	}
	return nil
}
