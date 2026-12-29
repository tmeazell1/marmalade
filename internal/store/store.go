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
	"strings"
	"time"

	"github.com/tmeazell1/marmalade/internal/dbmigrate"
	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/obs"
	_ "modernc.org/sqlite"
)

const (
	resolvedRetention = 30 * 24 * time.Hour
	runRetention      = 30 * 24 * time.Hour
	progressRetention = 7 * 24 * time.Hour
)

type Store struct{ db *sql.DB }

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
