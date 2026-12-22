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
	var current int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return fmt.Errorf("could not read schema version: %w", err)
	}
	if current < 0 || current > len(steps) {
		return fmt.Errorf("database schema version %d is newer than this release supports (%d)", current, len(steps))
	}
	for version := current; version < len(steps); version++ {
		if err := applyStep(ctx, db, version+1, steps[version]); err != nil {
			return fmt.Errorf("schema upgrade to version %d failed: %w", version+1, err)
		}
	}
	return nil
}

func applyStep(ctx context.Context, db *sql.DB, version int, step Step) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range step {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	// PRAGMA does not accept bound parameters; version is an int we control.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		return err
	}
	return tx.Commit()
}
