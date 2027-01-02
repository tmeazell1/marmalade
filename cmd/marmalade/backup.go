package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func runBackup(ctx context.Context, o options, out, errOut io.Writer) int {
	if (o.backupDir == "") == (o.backupRoot == "") {
		report(errOut, "Backup requires exactly one of --output or --output-root.")
		return 2
	}
	if o.backupRoot != "" && (o.backupRetention < 1 || o.backupRetention > 3650) {
		report(errOut, "Backup retention must be between 1 and 3650 days.")
		return 2
	}
	statePath, err := dataPath(o.statePath, "state.sqlite")
	if err != nil {
		report(errOut, "Backup error:", err)
		return 1
	}
	budgetPath, err := dataPath(o.budgetPath, "budget.sqlite")
	if err != nil {
		report(errOut, "Backup error:", err)
		return 1
	}
	destination := o.backupDir
	if o.backupRoot != "" {
		root, err := prepareBackupRoot(o.backupRoot)
		if err != nil {
			report(errOut, "Backup error:", err)
			return 1
		}
		destination = filepath.Join(root, "marmalade-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	}
	if err := backupDatabases(ctx, statePath, budgetPath, destination); err != nil {
		report(errOut, "Backup failed; any output directory without COMPLETE is incomplete:", err)
		return 1
	}
	if o.backupRoot != "" {
		if err := pruneBackups(ctx, destination, o.backupRetention); err != nil {
			report(errOut, "Backup completed, but old backup cleanup failed:", err)
			return 1
		}
	}
	if _, err := fmt.Fprintln(out, "Backup complete. For migration or rollback, take the backup with all Marmalade instances stopped."); err != nil {
		report(errOut, "Could not report backup result:", err)
		return 1
	}
	return 0
}

func prepareBackupRoot(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("could not resolve backup root: %w", err)
	}
	if filepath.Dir(absolute) == absolute {
		return "", errors.New("backup root cannot be a filesystem root")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not locate the user home directory: %w", err)
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("could not resolve the user home directory: %w", err)
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", fmt.Errorf("could not resolve the user home directory: %w", err)
	}
	relative, err := filepath.Rel(home, absolute)
	if err != nil || relative == "." || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("backup root must be a child directory of the user home")
	}
	created := false
	info, err := os.Lstat(absolute)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(absolute, 0700); err != nil {
			return "", fmt.Errorf("could not create backup root: %w", err)
		}
		created = true
		info, err = os.Lstat(absolute)
	}
	if err != nil {
		return "", fmt.Errorf("could not inspect backup root: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("backup root must be a real directory, not a symlink")
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("could not resolve backup root: %w", err)
	}
	relative, err = filepath.Rel(home, resolved)
	if err != nil || relative == "." || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("backup root must resolve to a child directory of the user home")
	}
	if created {
		if err := os.Chmod(absolute, 0700); err != nil {
			return "", fmt.Errorf("could not protect backup root: %w", err)
		}
	} else if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return "", errors.New("existing backup root must not be accessible by group or others")
	}
	return absolute, nil
}

func pruneBackups(ctx context.Context, current string, retentionDays int) error {
	if retentionDays < 1 || retentionDays > 3650 {
		return errors.New("backup retention must be between 1 and 3650 days")
	}
	root, err := filepath.Abs(filepath.Dir(current))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("could not list backup root: %w", err)
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "marmalade-") {
			continue
		}
		stamp := strings.TrimPrefix(name, "marmalade-")
		created, err := time.Parse("20060102T150405.000000000Z", stamp)
		if err != nil || !created.Before(cutoff) || !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		marker := filepath.Join(path, "COMPLETE")
		markerInfo, err := os.Lstat(marker)
		if err != nil || !markerInfo.Mode().IsRegular() {
			continue
		}
		contents, err := os.ReadFile(marker)
		if err != nil || string(contents) != "Both snapshots passed SQLite integrity checks.\n" {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("could not remove expired backup %s: %w", name, err)
		}
	}
	return nil
}

func backupDatabases(ctx context.Context, statePath, budgetPath, dest string) error {
	stateInfo, err := os.Stat(statePath)
	if err != nil {
		return fmt.Errorf("could not inspect state database: %w", err)
	}
	budgetInfo, err := os.Stat(budgetPath)
	if err != nil {
		return fmt.Errorf("could not inspect budget database: %w", err)
	}
	if !stateInfo.Mode().IsRegular() || !budgetInfo.Mode().IsRegular() || os.SameFile(stateInfo, budgetInfo) {
		return errors.New("state and budget must be distinct regular files")
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		return fmt.Errorf("could not create new private backup directory: %w", err)
	}
	for _, item := range []struct {
		source, name, table string
	}{
		{statePath, "state.sqlite", "findings"},
		{budgetPath, "budget.sqlite", "reservations"},
	} {
		target := filepath.Join(dest, item.name)
		if err := vacuumBackup(ctx, item.source, target, item.table); err != nil {
			return fmt.Errorf("could not back up %s: %w", item.name, err)
		}
	}
	marker := filepath.Join(dest, "COMPLETE")
	if err := os.WriteFile(marker+".tmp", []byte("Both snapshots passed SQLite integrity checks.\n"), 0600); err != nil {
		return fmt.Errorf("could not write backup marker: %w", err)
	}
	if err := os.Rename(marker+".tmp", marker); err != nil {
		return fmt.Errorf("could not publish backup marker: %w", err)
	}
	return nil
}

func readOnlySQLite(path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	pathURL := filepath.ToSlash(absolute)
	if !strings.HasPrefix(pathURL, "/") {
		pathURL = "/" + pathURL
	}
	u := url.URL{Scheme: "file", Path: pathURL, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func vacuumBackup(ctx context.Context, source, target, expectedTable string) (result error) {
	db, err := readOnlySQLite(source)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, db.Close()) }()
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout=10000`); err != nil {
		return err
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, expectedTable).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return errors.New("database does not have the expected schema")
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, target); err != nil {
		return err
	}
	if err := os.Chmod(target, 0600); err != nil {
		return err
	}
	copyDB, err := readOnlySQLite(target)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, copyDB.Close()) }()
	var check string
	if err := copyDB.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return fmt.Errorf("SQLite integrity check failed: %s", check)
	}
	return nil
}
