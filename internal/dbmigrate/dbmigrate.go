// Package dbmigrate applies ordered, transactional schema upgrades to a SQLite database.
package dbmigrate

import (
	"context"
	"database/sql"
	"fmt"
)

// Step is the set of statements that upgrades the schema by one version.
// Steps must never be edited or reordered after release; append new ones.
type Step []string

// Apply upgrades db to len(steps), recording progress in PRAGMA user_version.
// Each step and its version bump commit together, so a failed step leaves the
// database at the previous version. A database from a newer release is refused
// rather than risking silent damage after a downgrade.
func Apply(ctx context.Context, db *sql.DB, steps []Step) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("could not obtain migration connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	for {
		done, err := applyStep(ctx, conn, steps)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func applyStep(ctx context.Context, conn *sql.Conn, steps []Step) (bool, error) {
	// Acquire the write lock before reading the version so another process
	// cannot apply the same step based on a stale schema version.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return false, fmt.Errorf("could not lock schema for upgrade: %w", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), `ROLLBACK`) }()
	var current int
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return false, fmt.Errorf("could not read schema version: %w", err)
	}
	if current < 0 || current > len(steps) {
		return false, fmt.Errorf("database schema version %d is newer than this release supports (%d)", current, len(steps))
	}
	if current == len(steps) {
		if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
			return false, fmt.Errorf("could not finish schema check: %w", err)
		}
		return true, nil
	}
	version := current + 1
	for _, statement := range steps[current] {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return false, fmt.Errorf("schema upgrade to version %d failed: %w", version, err)
		}
	}
	// PRAGMA does not accept bound parameters; version is an int we control.
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		return false, fmt.Errorf("schema upgrade to version %d failed: %w", version, err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return false, fmt.Errorf("schema upgrade to version %d failed: %w", version, err)
	}
	return false, nil
}
