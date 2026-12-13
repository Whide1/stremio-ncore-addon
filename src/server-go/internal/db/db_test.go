package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rawMem(t *testing.T) *sql.DB {
	t.Helper()
	d, err := openRaw(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func tableExists(t *testing.T, d *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func gooseVersion(t *testing.T, d *sql.DB) int64 {
	t.Helper()
	p, err := newProvider(d)
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.GetDBVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func seedDrizzle(t *testing.T, d *sql.DB, names []string) {
	t.Helper()
	if _, err := d.Exec(`CREATE TABLE __drizzle_migrations (id INTEGER PRIMARY KEY, hash text NOT NULL, created_at numeric, name text, applied_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, err := d.Exec(`INSERT INTO __drizzle_migrations (hash, created_at, name) VALUES ('h', 1, ?)`, n); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDrizzleMigrationListMatchesTSServer(t *testing.T) {
	entries, err := os.ReadDir("../../../server/db/migrations")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if strings.Join(names, ",") != strings.Join(drizzleMigrations, ",") {
		t.Fatalf("TS migrations %v != drizzleMigrations %v", names, drizzleMigrations)
	}
}

func TestMigrateFreshDB(t *testing.T) {
	d, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, n := range []string{"configuration", "users", "sessions", "torrents", "users_torrents", "torbox_torrents"} {
		if !tableExists(t, d, n) {
			t.Errorf("missing table %s", n)
		}
	}
	for _, n := range []string{"device_tokens", "__drizzle_migrations"} {
		if tableExists(t, d, n) {
			t.Errorf("unexpected table %s", n)
		}
	}
	if v := gooseVersion(t, d); v != 1 {
		t.Fatalf("version = %d", v)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	d, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if v := gooseVersion(t, d); v != 1 {
		t.Fatalf("version = %d", v)
	}
}

func TestForeignKeysOn(t *testing.T) {
	d, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var fk int
	if err := d.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d", fk)
	}
}

func TestPathFor(t *testing.T) {
	dir := t.TempDir()
	p := PathFor(dir)
	if p != filepath.Join(dir, "config", "sna.db") {
		t.Fatal(p)
	}
	if st, err := os.Stat(filepath.Join(dir, "config")); err != nil || !st.IsDir() {
		t.Fatal("config dir not created")
	}
	d, err := Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
}

func TestLegacyDrizzleComplete(t *testing.T) {
	d := rawMem(t)
	seedDrizzle(t, d, drizzleMigrations)
	if err := Migrate(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM __drizzle_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(drizzleMigrations) {
		t.Fatalf("drizzle rows = %d", n)
	}
}

func TestLegacyDrizzleIncomplete(t *testing.T) {
	d := rawMem(t)
	seedDrizzle(t, d, drizzleMigrations[:len(drizzleMigrations)-1])
	err := Migrate(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "update to the latest TypeScript server version") {
		t.Fatalf("err = %v", err)
	}
	if tableExists(t, d, "goose_db_version") {
		t.Fatal("goose_db_version should not exist")
	}
}

func TestLegacyDrizzleNoNameColumn(t *testing.T) {
	d := rawMem(t)
	if _, err := d.Exec(`CREATE TABLE __drizzle_migrations (id INTEGER PRIMARY KEY, hash text NOT NULL, created_at numeric)`); err != nil {
		t.Fatal(err)
	}
	err := Migrate(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "update to the latest TypeScript server version") {
		t.Fatalf("err = %v", err)
	}
}
