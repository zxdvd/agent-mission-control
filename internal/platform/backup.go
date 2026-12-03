package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

// LockDatabase reserves the SQLite file for one server or offline backup.
// The lock file persists so all contenders always lock the same inode.
func LockDatabase(path string) (string, func() error, error) {
	if path == "" || path == ":memory:" {
		return "", nil, errors.New("a local database file path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
		return "", nil, err
	}
	absolute, err = CanonicalDatabasePath(absolute)
	if err != nil {
		return "", nil, err
	}
	guard := flock.New(absolute+".lock", flock.SetPermissions(0600))
	locked, err := guard.TryLock()
	if err != nil {
		return "", nil, fmt.Errorf("lock database: %w", err)
	}
	if !locked {
		return "", nil, fmt.Errorf("database %s is already in use", absolute)
	}
	return absolute, guard.Close, nil
}

// Backup writes a consistent copy of a stopped server's database. The output
// is published only after SQLite has completed the snapshot.
func Backup(ctx context.Context, source, destination string) error {
	if destination == "" {
		return errors.New("backup output path is required")
	}
	if _, err := os.Stat(source); err != nil {
		return fmt.Errorf("open backup source: %w", err)
	}
	path, release, err := LockDatabase(source)
	if err != nil {
		return err
	}
	defer release()

	db, err := openDatabase(ctx, path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	file, err := os.CreateTemp(filepath.Dir(destination), ".pmc-backup-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err := file.Close(); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", name); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	if err := markRestoredBackup(ctx, name); err != nil {
		return fmt.Errorf("mark backup for reconciliation: %w", err)
	}
	if err := os.Link(name, destination); err != nil {
		return fmt.Errorf("publish backup: %w", err)
	}
	return nil
}

// RestorePending reports whether the copy still requires runtime reconciliation.
func RestorePending(ctx context.Context, db *sql.DB) (bool, error) {
	var pending bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pmc_maintenance WHERE marker = 'restored_backup')").Scan(&pending)
	return pending, err
}

// ConfirmRestore clears the execution hold after the operator reconciles the copy.
func ConfirmRestore(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, "DELETE FROM pmc_maintenance WHERE marker = 'restored_backup'")
	return err
}

func markRestoredBackup(ctx context.Context, path string) error {
	copy, err := openDatabase(ctx, path, false)
	if err != nil {
		return err
	}
	defer copy.Close()
	if _, err := copy.ExecContext(ctx, "INSERT OR IGNORE INTO pmc_maintenance(marker) VALUES ('restored_backup')"); err != nil {
		return err
	}
	var busy, logFrames, checkpointed int
	if err := copy.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("could not checkpoint restored backup")
	}
	return copy.Close()
}

// CanonicalDatabasePath returns the workspace identity used for database locks
// and host-managed sidecars. Looking up preferences never creates a database.
func CanonicalDatabasePath(path string) (string, error) {
	if path == "" || path == ":memory:" {
		return "", errors.New("a local database file path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(absolute); err == nil {
		absolute, err = filepath.EvalSymlinks(absolute)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(absolute)
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("database path must be a regular file")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		dir, err := filepath.EvalSymlinks(filepath.Dir(absolute))
		if err != nil {
			return "", err
		}
		absolute = filepath.Join(dir, filepath.Base(absolute))
	} else {
		return "", err
	}
	return absolute, nil
}
