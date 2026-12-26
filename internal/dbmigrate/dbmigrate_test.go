package dbmigrate

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestConcurrentUpgradesSerializeVersionChecks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.sqlite")
	const workers = 8
	dbs := make([]*sql.DB, workers)
	for i := range dbs {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(`PRAGMA busy_timeout=10000`); err != nil {
			t.Fatal(err)
		}
		dbs[i] = db
		t.Cleanup(func() { _ = db.Close() })
	}
	steps := []Step{{`CREATE TABLE t (a INTEGER)`}, {`ALTER TABLE t ADD COLUMN b TEXT`}}
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for _, db := range dbs {
		wg.Add(1)
		go func(db *sql.DB) {
			defer wg.Done()
			<-start
			errs <- Apply(context.Background(), db, steps)
		}(db)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent upgrade failed: %v", err)
		}
	}
	if got := version(t, dbs[0]); got != len(steps) {
		t.Fatalf("version = %d, want %d", got, len(steps))
	}
}

func version(t *testing.T, db *sql.DB) (v int) {
	t.Helper()
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestApplyUpgradesInOrderAndIsIdempotent(t *testing.T) {
	db, ctx := open(t), context.Background()
	steps := []Step{{`CREATE TABLE t (a INTEGER)`}, {`ALTER TABLE t ADD COLUMN b TEXT NOT NULL DEFAULT 'x'`}}
	for range 2 {
		if err := Apply(ctx, db, steps); err != nil {
			t.Fatal(err)
		}
	}
	if version(t, db) != 2 {
		t.Fatalf("version = %d", version(t, db))
	}
	if _, err := db.Exec(`INSERT INTO t(a) VALUES (1)`); err != nil {
		t.Fatalf("migrated column missing: %v", err)
	}
}

func TestFailedStepRollsBackAndNewerDatabasesAreRefused(t *testing.T) {
	db, ctx := open(t), context.Background()
	err := Apply(ctx, db, []Step{{`CREATE TABLE t (a INTEGER)`}, {`CREATE TABLE u (a INTEGER)`, `NOT SQL`}})
	if err == nil || !strings.Contains(err.Error(), "version 2") || version(t, db) != 1 {
		t.Fatalf("failed upgrade handling: %v, version %d", err, version(t, db))
	}
	if _, err := db.Exec(`SELECT * FROM u`); err == nil {
		t.Fatal("partial step was committed")
	}
	if _, err := db.Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db, []Step{{`CREATE TABLE t (a INTEGER)`}}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer database accepted: %v", err)
	}
}
