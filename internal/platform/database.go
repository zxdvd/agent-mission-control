package platform

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

//go:embed 00001_activity.sql
var activityMigration string

// Open creates or opens the database and applies pending migrations before use.
// Pass migrations in version order and append new migrations at the end.
func Open(path string, migrations ...string) (*sql.DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := openDatabase(ctx, path, true)
	if err != nil {
		return nil, err
	}
	files := make(fstest.MapFS)
	files["00001_activity.sql"] = &fstest.MapFile{Data: []byte(activityMigration)}
	for i, migration := range migrations {
		files[fmt.Sprintf("%05d_domain.sql", i+2)] = &fstest.MapFile{Data: []byte(migration)}
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, files)
	if err == nil {
		var version int64
		version, err = provider.GetDBVersion(ctx)
		if err == nil && version > int64(len(files)) {
			err = fmt.Errorf("database is at migration %d, this server supports through %d", version, len(files))
		}
	}
	if err == nil {
		_, err = provider.Up(ctx)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("apply migrations: %w", err)
	}
	return db, nil
}

func openDatabase(ctx context.Context, path string, create bool) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("database path is empty")
	}
	var location url.URL
	query := url.Values{}
	if path == ":memory:" {
		location = url.URL{Scheme: "file", Opaque: ":memory:"}
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if create {
			if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
				return nil, err
			}
			file, err := os.OpenFile(absolute, os.O_RDONLY|os.O_CREATE, 0600)
			if err != nil {
				return nil, err
			}
			if err := file.Close(); err != nil {
				return nil, err
			}
		}
		path = filepath.ToSlash(absolute)
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		location = url.URL{Scheme: "file", Path: path}
		query.Set("mode", "rw")
	}
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "journal_mode(WAL)")
	query.Add("_pragma", "synchronous(FULL)")
	query.Add("_pragma", "foreign_keys(ON)")
	location.RawQuery = query.Encode()

	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := checkDatabase(ctx, db, path != ":memory:"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func checkDatabase(ctx context.Context, db *sql.DB, requireWAL bool) error {
	version, err := SQLiteVersion(ctx, db)
	if err != nil {
		return fmt.Errorf("open SQLite: %w", err)
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil ||
		major < 3 || (major == 3 && (minor < 51 || (minor == 51 && patch < 3))) {
		return fmt.Errorf("SQLite %s is older than the required version 3.51.3", version)
	}
	if requireWAL {
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
			return err
		}
		if mode != "wal" {
			return fmt.Errorf("SQLite uses %q journal mode, WAL is required", mode)
		}
	}
	return nil
}

// SQLiteVersion reports the version of the SQLite engine in the running server.
func SQLiteVersion(ctx context.Context, db *sql.DB) (string, error) {
	var version string
	err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version)
	return version, err
}
