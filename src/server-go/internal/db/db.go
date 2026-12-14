// Package db opens the SQLite database and runs migrations.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/env"
	_ "modernc.org/sqlite"
)

const pragmas = "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

// PathFor returns <addonDir>/config/sna.db, creating the config dir.
func PathFor(addonDir string) string {
	dir := env.ConfigDir(addonDir)
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, "sna.db")
}

// openRaw opens the database with pragmas and a single connection, without migrating.
func openRaw(path string) (*sql.DB, error) {
	var dsn string
	if path == ":memory:" {
		dsn = "file::memory:?" + pragmas
	} else {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		dsn = (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String() + "?" + pragmas
	}
	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(1)
	return d, nil
}

// Open opens the database at path (":memory:" for in-memory) and migrates it.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	d, err := openRaw(path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := Migrate(ctx, d); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}
