package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestBackupAndRestoreLiveSQLiteDatabases(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "with # space")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.sqlite")
	budgetPath := filepath.Join(dir, "budget.sqlite")
	state, err := store.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ledger, err := budget.Open(budgetPath, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if err := state.SaveFamilyExchange(ctx, "alice", "conversation", "question", "answer", "[]", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reserve(ctx, "gpt-6-luna", 100, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statePath + "-wal"); err != nil {
		t.Fatalf("expected a live WAL: %v", err)
	}
	backupDir := filepath.Join(dir, "backup")
	var out, diagnostics bytes.Buffer
	args := []string{"backup", "--state-db", statePath, "--budget-db", budgetPath, "--output", backupDir}
	if code := runIO(ctx, args, strings.NewReader(""), &out, &diagnostics); code != 0 {
		t.Fatalf("backup failed: %s", diagnostics.String())
	}
	for _, name := range []string{"state.sqlite", "budget.sqlite", "COMPLETE"} {
		info, err := os.Stat(filepath.Join(backupDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatalf("%s has unexpected permissions %v", name, info.Mode())
		}
	}
	if info, err := os.Stat(backupDir); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {
		t.Fatalf("backup directory is not private: %v", err)
	}
	restoreDir := t.TempDir()
	for _, name := range []string{"state.sqlite", "budget.sqlite"} {
		data, err := os.ReadFile(filepath.Join(backupDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(restoreDir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	restored, err := store.Open(filepath.Join(restoreDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	history, err := restored.FamilyHistory(ctx, "alice")
	if err != nil || len(history) != 1 || history[0].Question != "question" || history[0].Answer != "answer" {
		t.Fatalf("WAL history was not restored: %+v %v", history, err)
	}
	restoredLedger, err := budget.Open(filepath.Join(restoreDir, "budget.sqlite"), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredLedger.Close()
	status, err := restoredLedger.Status(ctx)
	if err != nil || status.Unsettled != 1 || status.ReservedUSD <= 0 {
		t.Fatalf("budget reservation was not restored: %+v %v", status, err)
	}
	out.Reset()
	diagnostics.Reset()
	if code := runIO(ctx, args, strings.NewReader(""), &out, &diagnostics); code == 0 {
		t.Fatal("backup overwrote an existing directory")
	}
	if _, err := os.Stat(filepath.Join(backupDir, "COMPLETE")); err != nil {
		t.Fatalf("existing backup was damaged: %v", err)
	}
}

func TestBackupRejectsMissingWrongOrDuplicateDatabases(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.sqlite")
	state, err := store.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, budgetPath string
	}{
		{"missing", filepath.Join(dir, "missing.sqlite")},
		{"same file", statePath},
		{"wrong schema", filepath.Join(dir, "wrong.sqlite")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "wrong schema" {
				wrong, err := store.Open(tc.budgetPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := wrong.Close(); err != nil {
					t.Fatal(err)
				}
			}
			dest := filepath.Join(dir, "backup-"+strings.ReplaceAll(tc.name, " ", "-"))
			if err := backupDatabases(context.Background(), statePath, tc.budgetPath, dest); err == nil {
				t.Fatal("invalid source was accepted")
			}
			if _, err := os.Stat(filepath.Join(dest, "COMPLETE")); !os.IsNotExist(err) {
				t.Fatalf("invalid backup has a completion marker: %v", err)
			}
		})
	}
}

func TestTimestampedBackupPrunesOnlyExpiredCompletedSnapshots(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.sqlite")
	budgetPath := filepath.Join(dir, "budget.sqlite")
	state, err := store.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(budgetPath, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(home, ".marmalade-backup-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(root, "backups")
	if err := os.Mkdir(backups, 0700); err != nil {
		t.Fatal(err)
	}
	makeSnapshot := func(stamp time.Time, complete bool) string {
		t.Helper()
		path := filepath.Join(backups, "marmalade-"+stamp.UTC().Format("20060102T150405.000000000Z"))
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if complete {
			if err := os.WriteFile(filepath.Join(path, "COMPLETE"), []byte("Both snapshots passed SQLite integrity checks.\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	oldComplete := makeSnapshot(time.Now().AddDate(0, 0, -40), true)
	oldIncomplete := makeSnapshot(time.Now().AddDate(0, 0, -40).Add(time.Second), false)
	recentComplete := makeSnapshot(time.Now().AddDate(0, 0, -2), true)
	if err := os.Mkdir(filepath.Join(backups, "marmalade-not-a-timestamp"), 0700); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	opts := options{
		statePath: statePath, budgetPath: budgetPath,
		backupRoot: backups, backupRetention: 30,
	}
	if code := runBackup(ctx, opts, &out, &diagnostics); code != 0 {
		t.Fatalf("scheduled backup failed: %s", diagnostics.String())
	}
	if _, err := os.Stat(oldComplete); !os.IsNotExist(err) {
		t.Fatalf("expired completed backup was retained: %v", err)
	}
	for _, path := range []string{oldIncomplete, recentComplete, filepath.Join(backups, "marmalade-not-a-timestamp")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("non-expired or incomplete data was removed: %s: %v", path, err)
		}
	}
	entries, err := os.ReadDir(backups)
	if err != nil || len(entries) != 4 {
		t.Fatalf("expected new backup plus three retained directories, entries=%d err=%v", len(entries), err)
	}
}

func TestBackupRootMustBePrivateChildOfHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prepareBackupRoot(filepath.Dir(home)); err == nil {
		t.Fatal("backup root outside home was accepted")
	}
	if _, err := prepareBackupRoot(home); err == nil {
		t.Fatal("home directory itself was accepted as backup root")
	}
	root, err := os.MkdirTemp(home, ".marmalade-backup-root-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if runtime.GOOS != "windows" {
		if err := os.Chmod(root, 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareBackupRoot(root); err == nil {
			t.Fatal("group/world-accessible backup root was accepted")
		}
		if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0755 {
			t.Fatalf("rejected backup root permissions were modified: info=%v err=%v", info, err)
		}
	}
}
