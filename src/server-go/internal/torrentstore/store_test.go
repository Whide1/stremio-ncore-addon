package torrentstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentengine"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentfile"
)

const (
	adminID = 1
	aliceID = 2
)

// fixture is a torrent built from files written under <root>/<name>/.
type fixture struct {
	root, name string
	torrent    []byte
	infoHash   string
	pieces     int
	files      map[string][]byte // relative to the torrent dir
}

func makeFixture(t *testing.T, name string, files map[string]int) fixture {
	t.Helper()
	root := t.TempDir()
	fx := fixture{root: root, name: name, files: map[string][]byte{}}
	rng := rand.New(rand.NewChaCha8([32]byte{byte(len(name)), 7}))
	for p, size := range files {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		full := filepath.Join(root, name, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
		fx.files[p] = data
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: ib}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	fx.torrent = buf.Bytes()
	fx.infoHash = mi.HashInfoBytes().HexString()
	fx.pieces = info.NumPieces()
	return fx
}

func firstMovie(t *testing.T) fixture {
	return makeFixture(t, "First.Movie", map[string]int{"First.Movie.mkv": 256 << 10, "First.Movie.srt": 1 << 10})
}

func secondMovie(t *testing.T) fixture {
	return makeFixture(t, "Second.Movie", map[string]int{"Second.Movie.mkv": 256 << 10, "Second.Movie.srt": 1 << 10})
}

// fakeNcore serves torrent files by source ID.
type fakeNcore struct {
	mu        sync.Mutex
	torrents  map[string][]byte // source ID -> .torrent
	seedReq   []string
	seedErr   error
	urls      atomic.Int32
	downloads atomic.Int32
	gate      chan struct{} // when set, Download waits for it to close
	panics    atomic.Bool   // Download panics while set
}

func newFakeNcore() *fakeNcore { return &fakeNcore{torrents: map[string][]byte{}} }

func (f *fakeNcore) add(id string, b []byte) {
	f.mu.Lock()
	f.torrents[id] = b
	f.mu.Unlock()
}

func (f *fakeNcore) TorrentURLByID(_ context.Context, id string) (string, error) {
	f.urls.Add(1)
	return "https://ncore.test/" + id, nil
}

func (f *fakeNcore) SeedRequiredInfoHashes(context.Context) ([]string, error) {
	return f.seedReq, f.seedErr
}

func (f *fakeNcore) Download(ctx context.Context, url string) ([]byte, *torrentfile.Details, error) {
	f.downloads.Add(1)
	if f.panics.Load() {
		panic("nCore parser exploded")
	}
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	f.mu.Lock()
	b, ok := f.torrents[strings.TrimPrefix(url, "https://ncore.test/")]
	f.mu.Unlock()
	if !ok {
		return nil, nil, errors.New("not found")
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		return nil, nil, err
	}
	return b, d, nil
}

type env struct {
	store *Store
	db    *sql.DB
	nc    *fakeNcore
	dir   string
}

func newEnv(t *testing.T) env {
	t.Helper()
	d := dbtest.Fixture(t)
	dir := t.TempDir()
	nc := newFakeNcore()
	s := &Store{DB: d, Ncore: nc, DownloadsDir: dir, Now: time.Now}
	e, err := torrentengine.New(torrentengine.Config{
		DownloadsDir:     dir,
		PreloadTorrent:   2, // no preloading: tests have no peers
		PreloadFile:      2,
		OnBitfield:       s.SaveBitfield,
		NoDHT:            true,
		DisableTrackers:  true,
		NoPortForwarding: true,
		DisableIPv6:      true,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	s.Engine = e
	return env{store: s, db: d, nc: nc, dir: dir}
}

func (e env) insertRow(t *testing.T, infoHash, name string, torrentFile, bitfield []byte) {
	t.Helper()
	if bitfield == nil {
		bitfield = []byte{}
	}
	if torrentFile == nil {
		torrentFile = []byte{}
	}
	if _, err := e.db.Exec(`INSERT INTO torrents (info_hash, type, name, bitfield, torrent_file, imdb_id) VALUES (?, 'movie', ?, ?, ?, 'tt1234567')`,
		infoHash, name, bitfield, torrentFile); err != nil {
		t.Fatal(err)
	}
}

func (e env) insertView(t *testing.T, userID int64, infoHash string, created, updated int64) {
	t.Helper()
	if _, err := e.db.Exec(`INSERT INTO users_torrents (user_id, torrent_info_hash, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		userID, infoHash, created, updated); err != nil {
		t.Fatal(err)
	}
}

func (e env) addUser(t *testing.T, name string) int64 {
	t.Helper()
	res, err := e.db.Exec(`INSERT INTO users (username, password_hash, role, preferred_resolutions, preferred_language) VALUES (?, 'x', 'user', '[]', 'en')`, name)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e env) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func viewTimes(t *testing.T, d *sql.DB, userID int64, infoHash string) (created, updated int64) {
	t.Helper()
	if err := d.QueryRow(`SELECT CAST(created_at AS INTEGER), CAST(updated_at AS INTEGER) FROM users_torrents WHERE user_id = ? AND torrent_info_hash = ?`,
		userID, infoHash).Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	return created, updated
}

func TestGetOrAddDownloadsStoresAndReturns(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("123", fx.torrent)

	if _, ok := e.store.Engine.Get(fx.infoHash); ok {
		t.Fatal("torrent present before add")
	}
	tor, err := e.store.GetOrAdd(context.Background(), adminID, "tt1234567", media.Movie, "123", fx.infoHash)
	if err != nil {
		t.Fatal(err)
	}
	if tor.InfoHash() != fx.infoHash || tor.Name() != "First.Movie" {
		t.Fatalf("torrent = %s %s", tor.InfoHash(), tor.Name())
	}
	var got []string
	for _, f := range tor.Files() {
		got = append(got, f.Name()+"|"+f.Path())
	}
	sort.Strings(got)
	want := []string{"First.Movie.mkv|First.Movie/First.Movie.mkv", "First.Movie.srt|First.Movie/First.Movie.srt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files = %v", got)
	}
	if g, ok := e.store.Engine.Get(fx.infoHash); !ok || g != tor {
		t.Fatal("not in engine")
	}

	var (
		typ, name, imdb string
		tf, bf          []byte
		bfNull          bool
	)
	if err := e.db.QueryRow(`SELECT type, name, imdb_id, torrent_file, bitfield, bitfield IS NULL FROM torrents WHERE info_hash = ?`, fx.infoHash).
		Scan(&typ, &name, &imdb, &tf, &bf, &bfNull); err != nil {
		t.Fatal(err)
	}
	if typ != "movie" || name != "First.Movie" || imdb != "tt1234567" || !bytes.Equal(tf, fx.torrent) || len(bf) != 0 || bfNull {
		t.Fatalf("row = %q %q %q tf=%v bf=%v null=%v", typ, name, imdb, bytes.Equal(tf, fx.torrent), bf, bfNull)
	}
	if n := e.count(t, `SELECT count(*) FROM users_torrents WHERE user_id = ? AND torrent_info_hash = ?`, adminID, fx.infoHash); n != 1 {
		t.Fatalf("views = %d", n)
	}
}

// Port of torrent.utils.test.ts getOrAddTorrent.
func TestGetOrAddExistingRecordsView(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("123", fx.torrent)
	ctx := context.Background()
	first, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Series, "123", fx.infoHash)
	if err != nil {
		t.Fatal(err)
	}

	again, err := e.store.GetOrAdd(ctx, aliceID, "tt1", media.Series, "123", fx.infoHash)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatal("different torrent returned")
	}
	if d := e.nc.downloads.Load(); d != 1 {
		t.Fatalf("downloads = %d", d)
	}
	if _, err := e.db.Exec(`UPDATE users_torrents SET updated_at = 0 WHERE user_id = ?`, aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.GetOrAdd(ctx, aliceID, "tt1", media.Series, "123", fx.infoHash); err != nil {
		t.Fatal(err)
	}
	if _, updated := viewTimes(t, e.db, aliceID, fx.infoHash); updated <= 0 {
		t.Fatalf("updated_at = %d", updated)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 1 {
		t.Fatalf("rows = %d", n)
	}
}

func TestGetOrAddConcurrent(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("123", fx.torrent)
	e.nc.gate = make(chan struct{})

	const n = 20
	var (
		wg      sync.WaitGroup
		started sync.WaitGroup
		results = make([]*torrentengine.Torrent, n)
		errs    = make([]error, n)
	)
	started.Add(n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started.Done()
			user := int64(adminID)
			if i%2 == 1 {
				user = aliceID
			}
			results[i], errs[i] = e.store.GetOrAdd(context.Background(), user, "tt1", media.Movie, "123", fx.infoHash)
		}()
	}
	started.Wait()
	time.Sleep(100 * time.Millisecond) // let every caller reach the shared add
	close(e.nc.gate)
	wg.Wait()

	for i := range n {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if results[i] == nil || results[i] != results[0] {
			t.Fatalf("caller %d got a different torrent", i)
		}
	}
	if u, d := e.nc.urls.Load(), e.nc.downloads.Load(); u != 1 || d != 1 {
		t.Fatalf("url lookups = %d, downloads = %d", u, d)
	}
	if c := e.count(t, `SELECT count(*) FROM torrents WHERE info_hash = ?`, fx.infoHash); c != 1 {
		t.Fatalf("rows = %d", c)
	}
	if l := e.store.Engine.List(); len(l) != 1 {
		t.Fatalf("engine torrents = %d", len(l))
	}
	if c := e.count(t, `SELECT count(*) FROM users_torrents WHERE torrent_info_hash = ?`, fx.infoHash); c != 2 {
		t.Fatalf("views = %d, want both users", c)
	}
}

func TestGetOrAddFailureIsNotCached(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	ctx := context.Background()
	if _, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Movie, "123", fx.infoHash); err == nil {
		t.Fatal("expected error for unknown torrent")
	}
	e.nc.add("123", fx.torrent)
	if _, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Movie, "123", fx.infoHash); err != nil {
		t.Fatal(err)
	}
}

// A panic in the detached add must reach the callers as an error, not crash
// the process or leave them waiting, and must not be cached.
func TestGetOrAddPanicBecomesError(t *testing.T) {
	e := newEnv(t)
	logs := captureLogs(t)
	fx := firstMovie(t)
	e.nc.add("1", fx.torrent)
	e.nc.panics.Store(true)

	_, err := e.store.GetOrAdd(context.Background(), adminID, "tt1", media.Movie, "1", fx.infoHash)
	if err == nil || !strings.Contains(err.Error(), "internal error: nCore parser exploded") {
		t.Fatalf("err = %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "nCore parser exploded") {
		t.Fatalf("logs = %q", out)
	}

	e.nc.panics.Store(false)
	if _, err := e.store.GetOrAdd(context.Background(), adminID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
		t.Fatalf("later GetOrAdd: %v", err)
	}
}

func TestGetOrAddInfoHashMismatch(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("123", fx.torrent)
	_, err := e.store.GetOrAdd(context.Background(), adminID, "tt1", media.Movie, "123", strings.Repeat("a", 40))
	if err == nil {
		t.Fatal("expected mismatch error")
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
}

// A row the engine lost (e.g. a failed load) is re-added from the row
// without downloading again.
func TestGetOrAddRowNotInEngine(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, nil)
	tor, err := e.store.GetOrAdd(context.Background(), aliceID, "tt1", media.Movie, "123", fx.infoHash)
	if err != nil {
		t.Fatal(err)
	}
	if tor.InfoHash() != fx.infoHash || e.nc.downloads.Load() != 0 {
		t.Fatalf("hash %s downloads %d", tor.InfoHash(), e.nc.downloads.Load())
	}
	if n := e.count(t, `SELECT count(*) FROM users_torrents WHERE user_id = ?`, aliceID); n != 1 {
		t.Fatalf("views = %d", n)
	}
}

func TestRecordViewUpsert(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.store.RecordView(ctx, aliceID, "abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE users_torrents SET created_at = 1000, updated_at = 2000`); err != nil {
		t.Fatal(err)
	}
	if err := e.store.RecordView(ctx, aliceID, "abc"); err != nil {
		t.Fatal(err)
	}
	created, updated := viewTimes(t, e.db, aliceID, "abc")
	if created != 1000 {
		t.Fatalf("created_at = %d", created)
	}
	if now := time.Now().UnixMilli(); updated < now-60_000 || updated > now+60_000 {
		t.Fatalf("updated_at = %d, now %d", updated, now)
	}
	if n := e.count(t, `SELECT count(*) FROM users_torrents`); n != 1 {
		t.Fatalf("rows = %d", n)
	}
}

func TestStatsShape(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, nil)
	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	stats, err := e.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(stats)
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 1 {
		t.Fatalf("stats = %s", b)
	}
	keys := func(m map[string]any) []string {
		var k []string
		for key := range m {
			k = append(k, key)
		}
		sort.Strings(k)
		return k
	}
	if got, want := keys(raw[0]), []string{"downloaded", "files", "infoHash", "name", "path", "progress", "size", "viewers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v", got)
	}
	if !bytes.Contains(b, []byte(`"viewers":[]`)) {
		t.Fatalf("viewers not []: %s", b)
	}
	files := raw[0]["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files = %v", files)
	}
	if got, want := keys(files[0].(map[string]any)), []string{"name", "path", "progress", "size"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("file keys = %v", got)
	}
	s := stats[0]
	if s.InfoHash != fx.infoHash || s.Name != fx.name || s.Size != (256<<10)+(1<<10) || s.Path != e.dir || s.Downloaded != 0 || s.Progress != 0 {
		t.Fatalf("summary = %+v", s)
	}
	paths := []string{s.Files[0].Path, s.Files[1].Path}
	sort.Strings(paths)
	if !reflect.DeepEqual(paths, []string{"First.Movie/First.Movie.mkv", "First.Movie/First.Movie.srt"}) {
		t.Fatalf("paths = %v", paths)
	}

	src := Summary{Source: "torbox", Files: []FileSummary{}, Viewers: []Viewer{{UserID: 1, Username: "a", FirstWatchedAt: 2, LastWatchedAt: 3}}}
	b, _ = json.Marshal(src)
	if !bytes.Contains(b, []byte(`"source":"torbox"`)) || !bytes.Contains(b, []byte(`{"userId":1,"username":"a","firstWatchedAt":2,"lastWatchedAt":3}`)) {
		t.Fatalf("summary json = %s", b)
	}
}

// Port of torrent.store.test.ts getStoreStats.
func TestStatsOrdersTorrentsAndViewers(t *testing.T) {
	e := newEnv(t)
	first, second := firstMovie(t), secondMovie(t)
	v1, v2, v3 := e.addUser(t, "first-viewer"), e.addUser(t, "second-viewer"), e.addUser(t, "third-viewer")
	e.insertRow(t, first.infoHash, first.name, first.torrent, nil)
	e.insertRow(t, second.infoHash, second.name, second.torrent, nil)
	e.insertRow(t, "notinengine", "x", []byte("garbage"), nil)
	ms := func(s string) int64 {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm.UnixMilli()
	}
	e.insertView(t, v1, first.infoHash, ms("2023-01-01T00:00:00Z"), ms("2025-01-01T00:00:00Z"))
	e.insertView(t, v2, first.infoHash, ms("2023-02-01T00:00:00Z"), ms("2025-02-01T00:00:00Z"))
	e.insertView(t, v3, second.infoHash, ms("2024-01-01T00:00:00Z"), ms("2024-01-01T00:00:00Z"))
	e.insertView(t, v3, "notinengine", ms("2026-01-01T00:00:00Z"), ms("2026-01-01T00:00:00Z"))

	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	stats, err := e.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 || stats[0].InfoHash != second.infoHash || stats[1].InfoHash != first.infoHash {
		t.Fatalf("order = %+v", stats)
	}
	want := []Viewer{
		{UserID: v2, Username: "second-viewer", FirstWatchedAt: ms("2023-02-01T00:00:00Z"), LastWatchedAt: ms("2025-02-01T00:00:00Z")},
		{UserID: v1, Username: "first-viewer", FirstWatchedAt: ms("2023-01-01T00:00:00Z"), LastWatchedAt: ms("2025-01-01T00:00:00Z")},
	}
	if !reflect.DeepEqual(stats[1].Viewers, want) {
		t.Fatalf("viewers = %+v", stats[1].Viewers)
	}
}

// Timestamps written by the column default (unixepoch('subsec')*1000) are
// REAL; they must still decode as integer milliseconds.
func TestStatsRealTimestamps(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("1", fx.torrent)
	if _, err := e.store.GetOrAdd(context.Background(), aliceID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
		t.Fatal(err)
	}
	stats, err := e.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || len(stats[0].Viewers) != 1 || stats[0].Viewers[0].Username != "alice" || stats[0].Viewers[0].LastWatchedAt <= 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

// Ports of torrent.store.test.ts getUnnecessaryTorrents.
func TestUnnecessaryRespectsRecentViews(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	e.store.Now = func() time.Time { return now }
	cutoff := now.UnixMilli() - 2*60*60*1000
	for _, h := range []string{"old", "boundary", "recent", "multiple-viewers", "no-viewers", "no-viewers-seed-required", "seed-required-old", "one-hour", "three-hours"} {
		e.insertRow(t, h, h, nil, nil)
	}
	e.insertView(t, adminID, "old", 0, cutoff-1)
	e.insertView(t, adminID, "boundary", 0, cutoff)
	e.insertView(t, adminID, "recent", 0, cutoff+1)
	e.insertView(t, adminID, "multiple-viewers", 0, cutoff-1)
	e.insertView(t, aliceID, "multiple-viewers", 0, cutoff+1)
	e.insertView(t, adminID, "seed-required-old", 0, cutoff-1)
	e.insertView(t, adminID, "one-hour", 0, now.Add(-time.Hour).UnixMilli())
	e.insertView(t, adminID, "three-hours", 0, now.Add(-3*time.Hour).UnixMilli())
	e.nc.seedReq = []string{"no-viewers-seed-required", "seed-required-old"}

	got, err := e.store.Unnecessary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(got, func(i, j int) bool { return got[i].InfoHash < got[j].InfoHash })
	want := []Unnecessary{{"boundary", "boundary"}, {"no-viewers", "no-viewers"}, {"old", "old"}, {"three-hours", "three-hours"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unnecessary = %+v", got)
	}

	e.nc.seedErr = errors.New("ncore down")
	if _, err := e.store.Unnecessary(context.Background()); err == nil {
		t.Fatal("expected seed-required error")
	}
}

func TestUnnecessaryEmptyIsNotNil(t *testing.T) {
	e := newEnv(t)
	got, err := e.store.Unnecessary(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %#v %v", got, err)
	}
}

func TestDeleteRemovesFiles(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("1", fx.torrent)
	ctx := context.Background()
	if _, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.dir, "First.Movie")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(e.dir, "Other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := e.store.Delete(ctx, fx.infoHash); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("dir still exists: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("sibling removed: %v", err)
	}
	if _, ok := e.store.Engine.Get(fx.infoHash); ok {
		t.Fatal("still in engine")
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	// Like TS, the views stay.
	if n := e.count(t, `SELECT count(*) FROM users_torrents`); n != 1 {
		t.Fatalf("views = %d", n)
	}
}

func TestDeleteSingleFileTorrent(t *testing.T) {
	e := newEnv(t)
	b, err := os.ReadFile("../torrentfile/testdata/single-file.torrent")
	if err != nil {
		t.Fatal(err)
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	e.insertRow(t, d.InfoHash, d.Name, b, nil)
	file := filepath.Join(e.dir, d.Files[0].Path)
	if err := os.WriteFile(file, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Delete(context.Background(), d.InfoHash); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
	if _, err := os.Stat(e.dir); err != nil {
		t.Fatalf("downloads dir removed: %v", err)
	}
}

// anacrolix creates files on first write only: a torrent that never got data
// has a row and an engine entry but nothing on disk. Delete must still drop it
// and remove the row, or it can never be deleted.
func TestDeleteNothingOnDisk(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, nil)
	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(e.dir, fx.name)); !os.IsNotExist(err) {
		t.Fatalf("torrent dir exists before any write: %v", err)
	}
	if err := e.store.Delete(context.Background(), fx.infoHash); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	if _, ok := e.store.Engine.Get(fx.infoHash); ok {
		t.Fatal("still in engine")
	}
}

func TestDeleteFailure(t *testing.T) {
	e := newEnv(t)
	// Unknown torrent: no files to delete.
	err := e.store.Delete(context.Background(), "unknown")
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 500 || he.Message != `Failed to delete torrent: "unknown"` {
		t.Fatalf("err = %#v", err)
	}
}

// captureLogs sends the default logger to a buffer for the test.
func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestDeleteRemoveFailureIsReportedAndLogged(t *testing.T) {
	e := newEnv(t)
	logs := captureLogs(t)
	fx := firstMovie(t)
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, nil)
	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.dir, fx.name), 0o755); err != nil {
		t.Fatal(err)
	}
	e.store.removeAll = func(string) error { return errors.New("disk on fire") }

	err := e.store.Delete(context.Background(), fx.infoHash)
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 500 || !strings.Contains(errors.Unwrap(err).Error(), "disk on fire") {
		t.Fatalf("err = %#v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 1 {
		t.Fatalf("rows = %d; the row must stay when the files could not be removed", n)
	}
	out := logs.String()
	if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, fx.infoHash) || !strings.Contains(out, "disk on fire") {
		t.Fatalf("logs = %q", out)
	}
}

func TestDeleteDir(t *testing.T) {
	cases := []struct {
		paths []string
		want  string
		ok    bool
	}{
		{[]string{"Movie/a.mkv", "Movie/b.srt"}, "Movie", true},
		{[]string{"Movie/a/b.mkv", "Movie/a/c.mkv"}, "Movie/a", true},
		{[]string{"movie.mkv"}, "movie.mkv", true},
		{[]string{"../evil/a", "../evil/b"}, "", false},
		{[]string{"/etc/passwd"}, "", false},
		{[]string{".."}, "", false},
		{[]string{"."}, "", false},
		{[]string{"a/../../x", "a/../../y"}, "", false},
		{[]string{"a/x", "b/y"}, "", false},
		{nil, "", false},
	}
	for _, c := range cases {
		got, err := deleteDir(c.paths)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("deleteDir(%q) = %q, %v", c.paths, got, err)
		}
	}
}

// Port of utils/files.test.ts getHighestCommonDir.
func TestHighestCommonDir(t *testing.T) {
	got, err := highestCommonDir([]string{"/user/downloads/MovieTitle/video1.mp4", "/user/downloads/MovieTitle/video2.mp4", "/user/downloads/MovieTitle/sample/video.mkv"})
	if err != nil || got != "/user/downloads/MovieTitle" {
		t.Fatalf("got %q %v", got, err)
	}
	got, err = highestCommonDir([]string{"projects/app/src/index.ts", "projects/app/src/utils/helpers.ts", "projects/app/src/components/Button.tsx"})
	if err != nil || got != "projects/app/src" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := highestCommonDir([]string{"/user/downloads/MovieTitle/video1.mp4", "/var/media/OtherMovie/video2.mp4"}); err == nil || !strings.Contains(err.Error(), "No common directory found") {
		t.Fatalf("err = %v", err)
	}
	got, err = highestCommonDir([]string{"/user/downloads/movie.mp4"})
	if err != nil || got != "/user/downloads/movie.mp4" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := highestCommonDir(nil); err == nil || err.Error() != "No file paths provided, cannot determine highest common directory" {
		t.Fatalf("err = %v", err)
	}
}

// Port of torrent.store.test.ts deleteUnnecessaryTorrents.
func TestDeleteUnnecessary(t *testing.T) {
	e := newEnv(t)
	required, unnecessary := firstMovie(t), secondMovie(t)
	old := time.Now().Add(-3 * time.Hour).UnixMilli()
	e.insertRow(t, required.infoHash, required.name, required.torrent, nil)
	e.insertRow(t, unnecessary.infoHash, unnecessary.name, unnecessary.torrent, nil)
	e.insertView(t, adminID, required.infoHash, old, old)
	e.insertView(t, adminID, unnecessary.infoHash, old, old)
	e.nc.seedReq = []string{required.infoHash}
	dir := filepath.Join(e.dir, "Second.Movie")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := e.store.DeleteUnnecessary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Deleted, []Unnecessary{{unnecessary.infoHash, unnecessary.name}}) || res.Failed == nil || len(res.Failed) != 0 {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("dir not removed")
	}
	if n := e.count(t, `SELECT count(*) FROM torrents WHERE info_hash = ?`, required.infoHash); n != 1 {
		t.Fatal("required torrent deleted")
	}
	if n := e.count(t, `SELECT count(*) FROM torrents WHERE info_hash = ?`, unnecessary.infoHash); n != 0 {
		t.Fatal("unnecessary torrent kept")
	}
}

func TestDeleteUnnecessaryReportsFailures(t *testing.T) {
	e := newEnv(t)
	required, unnecessary := firstMovie(t), secondMovie(t)
	old := time.Now().Add(-3 * time.Hour).UnixMilli()
	e.insertRow(t, required.infoHash, required.name, required.torrent, nil)
	e.insertRow(t, unnecessary.infoHash, unnecessary.name, unnecessary.torrent, nil)
	e.insertView(t, adminID, required.infoHash, old, old)
	e.insertView(t, adminID, unnecessary.infoHash, old, old)
	e.nc.seedReq = []string{required.infoHash}
	if err := os.MkdirAll(filepath.Join(e.dir, unnecessary.name), 0o755); err != nil {
		t.Fatal(err)
	}
	e.store.removeAll = func(string) error { return errors.New("permission denied") }

	res, err := e.store.DeleteUnnecessary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted == nil || len(res.Deleted) != 0 || len(res.Failed) != 1 {
		t.Fatalf("res = %+v", res)
	}
	f := res.Failed[0]
	if f.Torrent != (Unnecessary{unnecessary.infoHash, unnecessary.name}) || f.Error.Message == "" {
		t.Fatalf("failure = %+v", f)
	}
	b, _ := json.Marshal(res)
	if !bytes.Contains(b, []byte(`"deleted":[]`)) || !bytes.Contains(b, []byte(`"failed":[{"torrent":{"infoHash":"`)) || !bytes.Contains(b, []byte(`"error":{"message":`)) {
		t.Fatalf("json = %s", b)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents WHERE info_hash = ?`, unnecessary.infoHash); n != 1 {
		t.Fatal("row removed on failure")
	}
}

// A torrent with nothing on disk (never downloaded) is deleted, not reported
// as a failure on every run.
func TestDeleteUnnecessaryNothingOnDisk(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	old := time.Now().Add(-3 * time.Hour).UnixMilli()
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, nil)
	e.insertView(t, adminID, fx.infoHash, old, old)
	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}

	res, err := e.store.DeleteUnnecessary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Deleted, []Unnecessary{{fx.infoHash, fx.name}}) || len(res.Failed) != 0 {
		t.Fatalf("res = %+v", res)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	if _, ok := e.store.Engine.Get(fx.infoHash); ok {
		t.Fatal("still in engine")
	}
}

// oldTorrentInEngine stores fx with a view three hours old and loads it into
// the engine.
func oldTorrentInEngine(t *testing.T, e env, fx fixture) *torrentengine.Torrent {
	t.Helper()
	old := time.Now().Add(-3 * time.Hour).UnixMilli()
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, nil)
	e.insertView(t, adminID, fx.infoHash, old, old)
	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	tor, ok := e.store.Engine.Get(fx.infoHash)
	if !ok {
		t.Fatal("not loaded")
	}
	return tor
}

// A player keeps one open-ended range request for a whole film, so the view
// recorded at its start can be older than two hours while it streams. A
// torrent with an open reader is neither listed nor deleted.
func TestUnnecessarySkipsTorrentsBeingStreamed(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	tor := oldTorrentInEngine(t, e, fx)
	r := tor.Files()[0].NewReader(context.Background())

	got, err := e.store.Unnecessary(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("listed while streaming: %+v %v", got, err)
	}
	res, err := e.store.DeleteUnnecessary(context.Background())
	if err != nil || len(res.Deleted) != 0 || len(res.Failed) != 0 {
		t.Fatalf("res = %+v %v", res, err)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 1 {
		t.Fatalf("rows = %d", n)
	}
	if _, ok := e.store.Engine.Get(fx.infoHash); !ok {
		t.Fatal("dropped while streaming")
	}

	_ = r.Close()
	res, err = e.store.DeleteUnnecessary(context.Background())
	if err != nil || !reflect.DeepEqual(res.Deleted, []Unnecessary{{fx.infoHash, fx.name}}) {
		t.Fatalf("after the reader closed: res = %+v %v", res, err)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
}

// A torrent viewed, or opened for streaming, between the listing and its
// deletion is skipped: neither deleted nor reported as a failure.
func TestDeleteUnnecessaryRechecksBeforeDeleting(t *testing.T) {
	t.Run("viewed", func(t *testing.T) {
		e := newEnv(t)
		fx := firstMovie(t)
		oldTorrentInEngine(t, e, fx)
		e.store.afterList = func() {
			if err := e.store.RecordView(context.Background(), aliceID, fx.infoHash); err != nil {
				t.Error(err)
			}
		}
		res, err := e.store.DeleteUnnecessary(context.Background())
		if err != nil || len(res.Deleted) != 0 || len(res.Failed) != 0 {
			t.Fatalf("res = %+v %v", res, err)
		}
		if n := e.count(t, `SELECT count(*) FROM torrents`); n != 1 {
			t.Fatalf("rows = %d", n)
		}
		if _, ok := e.store.Engine.Get(fx.infoHash); !ok {
			t.Fatal("dropped after a fresh view")
		}
	})
	t.Run("streaming", func(t *testing.T) {
		e := newEnv(t)
		fx := firstMovie(t)
		tor := oldTorrentInEngine(t, e, fx)
		var r io.Closer
		e.store.afterList = func() { r = tor.Files()[0].NewReader(context.Background()) }
		t.Cleanup(func() {
			if r != nil {
				_ = r.Close()
			}
		})
		res, err := e.store.DeleteUnnecessary(context.Background())
		if err != nil || len(res.Deleted) != 0 || len(res.Failed) != 0 {
			t.Fatalf("res = %+v %v", res, err)
		}
		if n := e.count(t, `SELECT count(*) FROM torrents`); n != 1 {
			t.Fatalf("rows = %d", n)
		}
	})
}

func TestLoadExistingUsesBitfield(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	// Data on disk, but zeroed: a re-verification would find no valid piece.
	for p, data := range fx.files {
		full := filepath.Join(e.dir, fx.name, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, make([]byte, len(data)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// WebTorrent bitfield: all pieces set, MSB first, padded to a byte.
	bf := make([]byte, (fx.pieces+7)/8)
	for i := range fx.pieces {
		bf[i>>3] |= 0x80 >> (i & 7)
	}
	e.insertRow(t, fx.infoHash, fx.name, fx.torrent, bf)
	e.insertRow(t, "broken", "broken", []byte("not a torrent"), nil)

	if err := e.store.LoadExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	tor, ok := e.store.Engine.Get(fx.infoHash)
	if !ok {
		t.Fatal("not loaded")
	}
	if tor.BytesCompleted() != tor.Length() {
		t.Fatalf("completed %d of %d", tor.BytesCompleted(), tor.Length())
	}
	time.Sleep(200 * time.Millisecond)
	if tor.BytesCompleted() != tor.Length() {
		t.Fatalf("re-verified: completed %d of %d", tor.BytesCompleted(), tor.Length())
	}
	if l := e.store.Engine.List(); len(l) != 1 {
		t.Fatalf("engine torrents = %d", len(l))
	}
}

func TestSaveBitfield(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, "abc", "abc", nil, nil)
	e.store.SaveBitfield("abc", torrentengine.Bitfield{0xF0, 0x80})
	var bf []byte
	if err := e.db.QueryRow(`SELECT bitfield FROM torrents WHERE info_hash = 'abc'`).Scan(&bf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bf, []byte{0xF0, 0x80}) {
		t.Fatalf("bitfield = %x", bf)
	}
	e.store.SaveBitfield("abc", nil)
	if n := e.count(t, `SELECT count(*) FROM torrents WHERE bitfield IS NOT NULL AND length(bitfield) = 0`); n != 1 {
		t.Fatal("nil bitfield not stored as empty blob")
	}
}

func TestFileSizesWithoutAdding(t *testing.T) {
	e := newEnv(t)
	b, err := os.ReadFile("../torrentfile/testdata/mentalist.torrent")
	if err != nil {
		t.Fatal(err)
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	e.nc.add("42", b)
	got, err := e.store.FileSizes(context.Background(), d.InfoHash, "42")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{}
	for _, f := range d.Files {
		want[f.Path] = f.Length
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sizes = %v", got)
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	if l := e.store.Engine.List(); len(l) != 0 {
		t.Fatal("added to engine")
	}

	fx := firstMovie(t)
	e.nc.add("1", fx.torrent)
	if _, err := e.store.GetOrAdd(context.Background(), adminID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
		t.Fatal(err)
	}
	before := e.nc.downloads.Load()
	got, err = e.store.FileSizes(context.Background(), fx.infoHash, "1")
	if err != nil {
		t.Fatal(err)
	}
	if e.nc.downloads.Load() != before {
		t.Fatal("downloaded although present in engine")
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !reflect.DeepEqual(keys, []string{"First.Movie/First.Movie.mkv", "First.Movie/First.Movie.srt"}) || got["First.Movie/First.Movie.mkv"] != 256<<10 {
		t.Fatalf("sizes = %v", got)
	}
}

// A GetOrAdd arriving while Delete is between Engine.Drop and removing the
// files waits for the delete and then adds the torrent afresh; it never
// re-adds the deleted row's torrent (a "zombie": in the engine, no row).
func TestGetOrAddWaitsForDelete(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("1", fx.torrent)
	ctx := context.Background()
	if _, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.dir, fx.name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	dropped, release := make(chan struct{}), make(chan struct{})
	waiting := make(chan struct{}, 1)
	e.store.afterDrop = func() {
		close(dropped)
		<-release
	}
	e.store.waitingForDelete = func() { waiting <- struct{}{} }

	delErr := make(chan error, 1)
	go func() { delErr <- e.store.Delete(ctx, fx.infoHash) }()
	<-dropped
	if _, ok := e.store.Engine.Get(fx.infoHash); ok {
		t.Fatal("still in engine after Drop")
	}

	type result struct {
		tor *torrentengine.Torrent
		err error
	}
	addRes := make(chan result, 1)
	go func() {
		tor, err := e.store.GetOrAdd(ctx, aliceID, "tt1", media.Movie, "1", fx.infoHash)
		addRes <- result{tor, err}
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("GetOrAdd did not wait for the delete")
	}
	select {
	case r := <-addRes:
		t.Fatalf("GetOrAdd returned during delete: %v", r.err)
	case <-time.After(50 * time.Millisecond):
	}
	if d := e.nc.downloads.Load(); d != 1 {
		t.Fatalf("downloads during delete = %d", d)
	}
	close(release)

	if err := <-delErr; err != nil {
		t.Fatal(err)
	}
	r := <-addRes
	if r.err != nil {
		t.Fatal(r.err)
	}
	// The add after the delete is a fresh one: new download, new row.
	if d := e.nc.downloads.Load(); d != 2 {
		t.Fatalf("downloads = %d, want a fresh download", d)
	}
	got, ok := e.store.Engine.Get(fx.infoHash)
	if !ok || got != r.tor {
		t.Fatal("re-added torrent not in engine")
	}
	if n := e.count(t, `SELECT count(*) FROM torrents WHERE info_hash = ?`, fx.infoHash); n != 1 {
		t.Fatalf("rows = %d: engine and rows disagree", n)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("old files survived: %v", err)
	}
}

// Engine and rows agree after GetOrAdd racing Delete, however they interleave.
func TestGetOrAddRacingDeleteLeavesNoZombie(t *testing.T) {
	for range 10 {
		e := newEnv(t)
		fx := firstMovie(t)
		e.nc.add("1", fx.torrent)
		ctx := context.Background()
		if _, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(e.dir, fx.name), 0o755); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = e.store.GetOrAdd(ctx, aliceID, "tt1", media.Movie, "1", fx.infoHash)
			}
		}()
		_ = e.store.Delete(ctx, fx.infoHash)
		close(stop)
		wg.Wait()
		_, inEngine := e.store.Engine.Get(fx.infoHash)
		rows := e.count(t, `SELECT count(*) FROM torrents WHERE info_hash = ?`, fx.infoHash)
		if inEngine != (rows == 1) {
			t.Fatalf("zombie: in engine %v, rows %d", inEngine, rows)
		}
	}
}

func TestDeleteUppercaseInfoHash(t *testing.T) {
	e := newEnv(t)
	fx := firstMovie(t)
	e.nc.add("1", fx.torrent)
	ctx := context.Background()
	if _, err := e.store.GetOrAdd(ctx, adminID, "tt1", media.Movie, "1", fx.infoHash); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.dir, fx.name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Delete(ctx, strings.ToUpper(fx.infoHash)); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.store.Engine.Get(fx.infoHash); ok {
		t.Fatal("still in engine")
	}
	if n := e.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("dir not removed")
	}
}
