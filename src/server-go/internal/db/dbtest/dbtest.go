// Package dbtest provides database helpers for tests.
package dbtest

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db"
)

// FixturePath returns the absolute path of the TS-created fixture database.
func FixturePath() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "testdata", "drizzle.db")
}

// Fixture opens a temp copy of the Drizzle-created fixture database.
func Fixture(t testing.TB) *sql.DB {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "sna.db")
	if err := CopyFixture(dst); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return open(t, dst)
}

// Memory opens a fresh, migrated in-memory database.
func Memory(t testing.TB) *sql.DB {
	t.Helper()
	return open(t, ":memory:")
}

// CopyFixture copies the fixture database to dst.
func CopyFixture(dst string) error {
	in, err := os.Open(FixturePath())
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func open(t testing.TB, path string) *sql.DB {
	t.Helper()
	d, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}
