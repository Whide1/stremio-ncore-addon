package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

// latestVersion is the newest goose migration.
const latestVersion = 3

// migrateTo applies the goose migrations up to version v on a fresh in-memory
// database.
func migrateTo(t *testing.T, v int64) *sql.DB {
	t.Helper()
	d := rawMem(t)
	p, err := newProvider(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	return d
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
	if v := gooseVersion(t, d); v != latestVersion {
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
	if v := gooseVersion(t, d); v != latestVersion {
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

func copyFixture(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "sna.db")
	b, err := os.ReadFile("testdata/drizzle.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst
}

func normDefault(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.NewReplacer("\"", "", "'", "", "`", "").Replace(s)
}

// schemaDump renders table_info, index_list/index_info and foreign_key_list
// of a table in a comparable form.
func schemaDump(t *testing.T, d *sql.DB, table string) string {
	t.Helper()
	var out []string
	rows, err := d.Query(`SELECT cid, name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		def := "<none>"
		if dflt.Valid {
			def = normDefault(dflt.String)
		}
		out = append(out, fmt.Sprintf("col %d %s %s notnull=%d default=%s pk=%d", cid, name, strings.ToLower(typ), notnull, def, pk))
	}
	rows.Close()

	type idx struct {
		name   string
		unique int
		origin string
	}
	var idxs []idx
	rows, err = d.Query(`SELECT name, "unique", origin FROM pragma_index_list(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var i idx
		if err := rows.Scan(&i.name, &i.unique, &i.origin); err != nil {
			t.Fatal(err)
		}
		idxs = append(idxs, i)
	}
	rows.Close()
	var idxOut []string
	for _, i := range idxs {
		var cols []string
		r, err := d.Query(`SELECT seqno, name FROM pragma_index_info(?) ORDER BY seqno`, i.name)
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			var seq int
			var c sql.NullString
			if err := r.Scan(&seq, &c); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, c.String)
		}
		r.Close()
		name := i.name
		if strings.HasPrefix(name, "sqlite_autoindex") {
			name = "auto"
		}
		idxOut = append(idxOut, fmt.Sprintf("index %s unique=%d origin=%s cols=%s", name, i.unique, i.origin, strings.Join(cols, ",")))
	}
	sort.Strings(idxOut)
	out = append(out, idxOut...)

	var fks []string
	rows, err = d.Query(`SELECT "from", "table", "to", on_update, on_delete, "match" FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var from, tbl, to, upd, del, match sql.NullString
		if err := rows.Scan(&from, &tbl, &to, &upd, &del, &match); err != nil {
			t.Fatal(err)
		}
		fks = append(fks, fmt.Sprintf("fk %s -> %s.%s update=%s delete=%s match=%s", from.String, tbl.String, to.String, upd.String, del.String, match.String))
	}
	rows.Close()
	sort.Strings(fks)
	return strings.Join(append(out, fks...), "\n")
}

func TestBaselineMatchesDrizzleSchema(t *testing.T) {
	legacy, err := openRaw(copyFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	// Only the baseline matches the TS server's schema; later migrations
	// change it on purpose.
	fresh := migrateTo(t, 1)
	for _, tbl := range []string{"configuration", "users", "sessions", "torrents", "users_torrents", "torbox_torrents"} {
		want := schemaDump(t, legacy, tbl)
		got := schemaDump(t, fresh, tbl)
		if want == "" {
			t.Fatalf("table %s missing in fixture", tbl)
		}
		if want != got {
			t.Errorf("table %s differs\n--- drizzle\n%s\n--- baseline\n%s", tbl, want, got)
		}
	}
}

func TestFixtureAdopted(t *testing.T) {
	d, err := Open(context.Background(), copyFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v := gooseVersion(t, d); v != latestVersion {
		t.Fatalf("version = %d", v)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM __drizzle_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 9 {
		t.Fatalf("drizzle rows = %d", n)
	}
	if err := d.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("users = %d", n)
	}
}

func TestTorboxCleanupMigrationKeepsExistingRows(t *testing.T) {
	d := migrateTo(t, 1)
	if _, err := d.Exec(`INSERT INTO configuration (local_ip, download_target) VALUES ('10.0.0.1', 'torbox')`); err != nil {
		t.Fatal(err)
	}
	// 0 is a row whose torrent was queued. Who added these torrents is not known
	// (added_by_addon 2).
	if _, err := d.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, created_at) VALUES ('aa', 7, 1000), ('bb', 0, 2000)`); err != nil {
		t.Fatal(err)
	}
	p, err := newProvider(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Query(`SELECT info_hash, torbox_id, created_at, ncore_id, last_video_id, seed_done_at, last_played_at, added_by_addon FROM torbox_torrents ORDER BY info_hash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var hash string
		var id, created, added int64
		var ncoreID, video sql.NullString
		var done, played sql.NullInt64
		if err := rows.Scan(&hash, &id, &created, &ncoreID, &video, &done, &played, &added); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %d %d %v %v %v %v %d", hash, id, created, ncoreID.Valid, video.Valid, done.Valid, played.Valid, added))
	}
	want := []string{"aa 7 1000 false false false false 2", "bb 0 2000 false false false false 2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	var film, series, queue, stop int64
	if err := d.QueryRow(`SELECT torbox_cleanup_film_keep_hours, torbox_cleanup_series_keep_days,
		torbox_cleanup_queue_keep_hours, torbox_cleanup_stop_seeding_series FROM configuration`).Scan(&film, &series, &queue, &stop); err != nil {
		t.Fatal(err)
	}
	if film != 12 || series != 14 || queue != 24 || stop != 1 {
		t.Fatalf("settings = %d %d %d %d", film, series, queue, stop)
	}
}

func TestSeedPauseMigration(t *testing.T) {
	d := migrateTo(t, 2)
	if _, err := d.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, created_at, seed_done_at, added_by_addon) VALUES ('aa', 7, 1000, 5, 1), ('ff', 9, 2000, NULL, 0)`); err != nil {
		t.Fatal(err)
	}
	rows := func() string {
		t.Helper()
		var got string
		if err := d.QueryRow(`SELECT group_concat(info_hash || ' ' || torbox_id || ' ' || created_at || ' ' || COALESCE(seed_done_at, '-') || ' ' || added_by_addon, '|')
			FROM (SELECT * FROM torbox_torrents ORDER BY info_hash)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	const want = "aa 7 1000 5 1|ff 9 2000 - 0"
	p, err := newProvider(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	if got := rows(); got != want {
		t.Fatalf("rows after up = %q, want %q", got, want)
	}
	// Nothing is paused at first.
	var paused int
	if err := d.QueryRow(`SELECT count(*) FROM torbox_torrents WHERE seed_paused_at IS NOT NULL OR seed_paused_for IS NOT NULL OR seed_paused_id IS NOT NULL`).Scan(&paused); err != nil || paused != 0 {
		t.Fatalf("%d rows are paused, %v", paused, err)
	}
	if _, err := d.Exec(`UPDATE torbox_torrents SET seed_paused_at = 3000, seed_paused_for = 'bb', seed_paused_id = 7 WHERE info_hash = 'aa'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if got := rows(); got != want {
		t.Fatalf("rows after down = %q, want %q", got, want)
	}
	if want, got := schemaDump(t, migrateTo(t, 2), "torbox_torrents"), schemaDump(t, d, "torbox_torrents"); want != got {
		t.Errorf("schema after Down differs\n--- version 2\n%s\n--- after down\n%s", want, got)
	}
}

func TestFixtureAdoptedGetsTorboxColumns(t *testing.T) {
	d, err := Open(context.Background(), copyFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var film int
	if err := d.QueryRow(`SELECT torbox_cleanup_film_keep_hours FROM configuration`).Scan(&film); err != nil || film != 12 {
		t.Fatalf("film keep hours = %d, %v", film, err)
	}
}

func TestTorboxCleanupMigrationDown(t *testing.T) {
	d := migrateTo(t, latestVersion)
	// Without the column, and after another Up, the foreign row would read as
	// the addon's: it goes.
	if _, err := d.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, added_by_addon) VALUES ('aa', 7, 1), ('ff', 9, 0)`); err != nil {
		t.Fatal(err)
	}
	p, err := newProvider(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	fresh := migrateTo(t, 1)
	for _, tbl := range []string{"configuration", "torbox_torrents"} {
		if want, got := schemaDump(t, fresh, tbl), schemaDump(t, d, tbl); want != got {
			t.Errorf("table %s after Down differs from the baseline\n--- baseline\n%s\n--- after down\n%s", tbl, want, got)
		}
	}
	var hashes string
	if err := d.QueryRow(`SELECT group_concat(info_hash) FROM torbox_torrents`).Scan(&hashes); err != nil || hashes != "aa" {
		t.Fatalf("rows after down = %q, %v; want aa", hashes, err)
	}
}
