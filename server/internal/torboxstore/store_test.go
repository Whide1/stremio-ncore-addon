package torboxstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	infoHash  = "abcdef1234567890abcdef1234567890abcdef12"
	sourceID  = "1234567"
	movieName = "The.Movie.2026"
	apiKey    = "TORBOX-SECRET-KEY"
)

var torrentBytes = []byte("torrent-file")

// --- fake nCore --------------------------------------------------------------

type fakeNcore struct {
	urls, downloads atomic.Int32
	panics          atomic.Bool // Download panics while set
}

func (f *fakeNcore) TorrentURLByID(_ context.Context, id string) (string, error) {
	f.urls.Add(1)
	return "https://ncore.test/" + id, nil
}

func (f *fakeNcore) SeedRequiredInfoHashes(context.Context) ([]string, error) { return nil, nil }

func (f *fakeNcore) Download(_ context.Context, url string) ([]byte, *torrentfile.Details, error) {
	f.downloads.Add(1)
	if f.panics.Load() {
		panic("nCore parser exploded")
	}
	if url != "https://ncore.test/"+sourceID {
		return nil, nil, errors.New("unexpected url " + url)
	}
	return torrentBytes, &torrentfile.Details{InfoHash: infoHash, Name: movieName}, nil
}

// --- fake TorBox -------------------------------------------------------------

type apiFile struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	ShortName string `json:"short_name"`
	Size      int64  `json:"size"`
}

type apiTorrent struct {
	ID               int64     `json:"id"`
	Hash             string    `json:"hash"`
	Name             string    `json:"name"`
	DownloadFinished bool      `json:"download_finished"`
	Progress         float64   `json:"progress"`
	DownloadState    string    `json:"download_state"`
	Files            []apiFile `json:"files"`
}

type upload struct {
	key, name string
	file      []byte
}

type fakeTorbox struct {
	mu        sync.Mutex
	torrents  map[int64]apiTorrent
	nextID    int64
	createErr string // TorBox error code returned by createtorrent
	getErr    string // TorBox error code returned by mylist?id=
	listErr   string // TorBox error code returned by mylist
	uploads   []upload
	gets      []int64
	lists     int
	gate      chan struct{} // when set, createtorrent waits for it to close
	keys      map[string]bool
}

func newFakeTorbox(t *testing.T) (*fakeTorbox, *torbox.Client) {
	f := &fakeTorbox{torrents: map[int64]apiTorrent{}, nextID: 5, keys: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &torbox.Client{BaseURL: srv.URL}
}

func fail(w http.ResponseWriter, code string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": code, "detail": "failed with " + code})
}

func ok(w http.ResponseWriter, data any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
}

func (f *fakeTorbox) serve(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case r.Method == "POST" && r.URL.Path == "/v1/api/torrents/createtorrent":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			fail(w, "BAD_FORM")
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			fail(w, "NO_FILE")
			return
		}
		b, _ := io.ReadAll(file)
		f.mu.Lock()
		f.keys[key] = true
		f.uploads = append(f.uploads, upload{key: key, name: r.FormValue("name"), file: b})
		gate := f.gate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.createErr != "" {
			fail(w, f.createErr)
			return
		}
		id := f.nextID
		f.nextID++
		f.torrents[id] = apiTorrent{ID: id, Hash: strings.ToUpper(infoHash), Name: r.FormValue("name"), DownloadState: "downloading", Files: []apiFile{}}
		ok(w, map[string]any{"torrent_id": id, "hash": strings.ToUpper(infoHash)})
	case r.Method == "GET" && r.URL.Path == "/v1/api/torrents/mylist":
		f.mu.Lock()
		defer f.mu.Unlock()
		f.keys[key] = true
		if s := r.URL.Query().Get("id"); s != "" {
			id, _ := strconv.ParseInt(s, 10, 64)
			f.gets = append(f.gets, id)
			if f.getErr != "" {
				fail(w, f.getErr)
				return
			}
			tor, found := f.torrents[id]
			if !found {
				fail(w, "ITEM_NOT_FOUND")
				return
			}
			ok(w, tor)
			return
		}
		f.lists++
		if f.listErr != "" {
			fail(w, f.listErr)
			return
		}
		list := []apiTorrent{}
		for _, tor := range f.torrents {
			list = append(list, tor)
		}
		ok(w, list)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeTorbox) put(tor apiTorrent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tor.Files == nil {
		tor.Files = []apiFile{}
	}
	f.torrents[tor.ID] = tor
}

func (f *fakeTorbox) set(fn func(*fakeTorbox)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeTorbox) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

func (f *fakeTorbox) uploadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uploads)
}

// --- env ---------------------------------------------------------------------

type env struct {
	store *Store
	db    *sql.DB
	tb    *fakeTorbox
	nc    *fakeNcore
}

func newEnv(t *testing.T) env {
	t.Helper()
	d := dbtest.Fixture(t)
	if _, err := d.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, apiKey); err != nil {
		t.Fatal(err)
	}
	tb, client := newFakeTorbox(t)
	nc := &fakeNcore{}
	s := &Store{
		DB:     d,
		Torbox: client,
		Config: &config.Store{DB: d, Users: &user.Store{DB: d}},
		Ncore:  nc,
	}
	return env{store: s, db: d, tb: tb, nc: nc}
}

func (e env) mapping(t *testing.T) (int64, bool) {
	t.Helper()
	var id int64
	err := e.db.QueryRow(`SELECT torbox_id FROM torbox_torrents WHERE info_hash = ?`, infoHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return id, true
}

func (e env) insertMapping(t *testing.T, hash string, id, createdAt int64) {
	t.Helper()
	if _, err := e.db.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, created_at) VALUES (?, ?, ?)`, hash, id, createdAt); err != nil {
		t.Fatal(err)
	}
}

// --- Ensure ------------------------------------------------------------------

func TestEnsureUploadsAndStoresMapping(t *testing.T) {
	e := newEnv(t)
	tor, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if tor.ID != 5 || tor.Name != movieName {
		t.Fatalf("got %+v", tor)
	}
	e.tb.mu.Lock()
	uploads := e.tb.uploads
	e.tb.mu.Unlock()
	if len(uploads) != 1 {
		t.Fatalf("uploads = %d", len(uploads))
	}
	u := uploads[0]
	if u.key != apiKey || u.name != movieName || !bytes.Equal(u.file, torrentBytes) {
		t.Fatalf("upload = %+v", u)
	}
	if id, ok := e.mapping(t); !ok || id != 5 {
		t.Fatalf("mapping = %d, %v", id, ok)
	}
}

func TestEnsureRefusesAReplacedTorrent(t *testing.T) {
	e := newEnv(t)
	other := strings.Repeat("ab", 20)
	_, err := e.store.Ensure(context.Background(), other, sourceID)
	if err == nil || !strings.Contains(err.Error(), "has info hash "+infoHash+", expected "+other) {
		t.Fatalf("err = %v", err)
	}
	if e.tb.uploadCount() != 0 {
		t.Fatal("a torrent with another info hash was uploaded")
	}
	if _, ok := e.mapping(t); ok {
		t.Fatal("mapping stored")
	}
	if _, err := e.store.Ensure(context.Background(), strings.ToUpper(infoHash), sourceID); err != nil {
		t.Fatalf("upper-case hash: %v", err)
	}
}

func TestEnsureUsesMappingWithoutReuploading(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 5, 1)
	e.tb.put(apiTorrent{ID: 5, Hash: infoHash, Name: movieName, DownloadState: "downloading"})
	tor, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err != nil || tor.ID != 5 {
		t.Fatalf("got %+v, %v", tor, err)
	}
	if e.tb.uploadCount() != 0 || e.nc.downloads.Load() != 0 || e.nc.urls.Load() != 0 {
		t.Fatalf("re-uploaded: uploads %d, downloads %d", e.tb.uploadCount(), e.nc.downloads.Load())
	}
}

func TestEnsureReuploadsWhenMappedTorrentIsGone(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 5, 1)
	e.tb.set(func(f *fakeTorbox) { f.nextID = 9 })
	tor, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err != nil || tor.ID != 9 {
		t.Fatalf("got %+v, %v", tor, err)
	}
	if id, _ := e.mapping(t); id != 9 {
		t.Fatalf("mapping = %d", id)
	}
}

func TestEnsureDoesNotReuploadWhenLookupFails(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 5, 1)
	e.tb.set(func(f *fakeTorbox) { f.getErr = "RATE_LIMIT_EXCEEDED" })
	_, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "RATE_LIMIT_EXCEEDED") {
		t.Fatalf("err = %v", err)
	}
	if e.tb.uploadCount() != 0 {
		t.Fatal("uploaded")
	}
	if id, _ := e.mapping(t); id != 5 {
		t.Fatalf("mapping = %d", id)
	}
}

func TestEnsureReusesExistingTorrentOnDuplicate(t *testing.T) {
	for _, code := range []string{"DOWNLOAD_EXISTS", "DUPLICATE_ITEM"} {
		t.Run(code, func(t *testing.T) {
			e := newEnv(t)
			e.tb.set(func(f *fakeTorbox) { f.createErr = code })
			e.tb.put(apiTorrent{ID: 11, Hash: strings.ToUpper(infoHash), Name: movieName, DownloadState: "downloading"})
			tor, err := e.store.Ensure(context.Background(), infoHash, sourceID)
			if err != nil || tor.ID != 11 {
				t.Fatalf("got %+v, %v", tor, err)
			}
			if id, _ := e.mapping(t); id != 11 {
				t.Fatalf("mapping = %d", id)
			}
		})
	}
}

func TestEnsureDuplicateWithoutMatchRethrows(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "DOWNLOAD_EXISTS" })
	_, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "DOWNLOAD_EXISTS") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := e.mapping(t); ok {
		t.Fatal("mapping stored")
	}
}

func TestEnsureRethrowsOtherCreateErrors(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	_, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "ACTIVE_LIMIT") {
		t.Fatalf("err = %v", err)
	}
	if e.tb.listCount() != 0 {
		t.Fatal("FindTorrentByHash was called")
	}
	if _, ok := e.mapping(t); ok {
		t.Fatal("mapping stored")
	}
}

func TestEnsureNotFoundAfterUpload(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "" })
	// The upload succeeds but the torrent vanishes before the re-read.
	e.tb.set(func(f *fakeTorbox) { f.getErr = "ITEM_NOT_FOUND" })
	_, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 502 || he.Message != "TorBox torrent 5 for "+infoHash+" could not be found" {
		t.Fatalf("err = %#v", err)
	}
}

func TestEnsureConcurrent(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.gate = make(chan struct{}) })
	const n = 10
	var wg sync.WaitGroup
	ids := make(chan int64, n)
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			tor, err := e.store.Ensure(context.Background(), infoHash, sourceID)
			if err != nil {
				errs <- err
				return
			}
			ids <- tor.ID
		})
	}
	// Let the first upload start, then let it finish.
	for e.tb.uploadCount() == 0 {
		runtime.Gosched()
	}
	e.tb.mu.Lock()
	close(e.tb.gate)
	e.tb.mu.Unlock()
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for id := range ids {
		if id != 5 {
			t.Fatalf("id = %d", id)
		}
	}
	if got := e.tb.uploadCount(); got != 1 {
		t.Fatalf("uploads = %d, want 1", got)
	}
	if got := e.nc.downloads.Load(); got != 1 {
		t.Fatalf("downloads = %d, want 1", got)
	}
}

func TestEnsureCallerCancelDoesNotFailOthers(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.gate = make(chan struct{}) })
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := e.store.Ensure(ctx, infoHash, sourceID)
		first <- err
	}()
	for e.tb.uploadCount() == 0 {
		runtime.Gosched()
	}
	second := make(chan error, 1)
	go func() {
		_, err := e.store.Ensure(context.Background(), infoHash, sourceID)
		second <- err
	}()
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first err = %v", err)
	}
	e.tb.mu.Lock()
	close(e.tb.gate)
	e.tb.mu.Unlock()
	if err := <-second; err != nil {
		t.Fatalf("second err = %v", err)
	}
	if got := e.tb.uploadCount(); got != 1 {
		t.Fatalf("uploads = %d", got)
	}
}

func TestEnsureFailureIsNotCached(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID); err == nil {
		t.Fatal("want error")
	}
	e.tb.set(func(f *fakeTorbox) { f.createErr = "" })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
}

// A panic in the detached Ensure must reach the callers as an error, not
// crash the process or leave them waiting, and must not be cached.
func TestEnsurePanicBecomesError(t *testing.T) {
	e := newEnv(t)
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	e.nc.panics.Store(true)

	_, err := e.store.Ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "internal error: nCore parser exploded") {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	if !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "nCore parser exploded") || strings.Contains(logs, apiKey) {
		t.Fatalf("logs = %q", logs)
	}

	e.nc.panics.Store(false)
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatalf("later Ensure: %v", err)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestAPIKeyMissing(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.Exec(`DELETE FROM torbox_torrents`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE configuration SET torbox_api_key = NULL`); err != nil {
		t.Fatal(err)
	}
	const msg = "TorBox is selected but no API key is configured."
	_, err := e.store.APIKey(context.Background())
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 500 || he.Message != msg {
		t.Fatalf("APIKey err = %#v", err)
	}
	_, err = e.store.Ensure(context.Background(), infoHash, sourceID)
	if !errors.As(err, &he) || he.Status != 500 || he.Message != msg {
		t.Fatalf("Ensure err = %#v", err)
	}
	if k, err := newEnv(t).store.APIKey(context.Background()); err != nil || k != apiKey {
		t.Fatalf("APIKey = %q, %v", k, err)
	}
}

func TestEnsureNeverLogsKey(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := newEnv(t)
	e.insertMapping(t, infoHash, 4, 1) // gone: logs a re-upload
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.db.Exec(`DELETE FROM torbox_torrents`); err != nil {
		t.Fatal(err)
	}
	_, err := e.store.Ensure(context.Background(), "ffffffffffffffffffffffffffffffffffffffff", sourceID)
	if err == nil || strings.Contains(err.Error(), apiKey) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(buf.String(), apiKey) {
		t.Fatalf("log contains the key: %s", buf.String())
	}
}

// --- Stats -------------------------------------------------------------------

func TestStatsEmptyDoesNotCallTorbox(t *testing.T) {
	e := newEnv(t)
	got, err := e.store.Stats(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %#v, %v", got, err)
	}
	if e.tb.listCount() != 0 {
		t.Fatal("listed TorBox torrents")
	}
}

func TestStatsShape(t *testing.T) {
	e := newEnv(t)
	const (
		older = "1111111111111111111111111111111111111111"
		newer = "2222222222222222222222222222222222222222"
	)
	e.insertMapping(t, older, 1, 1000)
	e.insertMapping(t, strings.ToUpper(newer), 2, 2000)
	e.tb.put(apiTorrent{ID: 1, Hash: strings.ToUpper(older), Name: "Older", DownloadFinished: true, Progress: 0.5, DownloadState: "uploading",
		Files: []apiFile{{ID: 0, Name: "Older/a.mkv", ShortName: "a.mkv", Size: 100}, {ID: 1, Name: "Older/b.srt", ShortName: "b.srt", Size: 3}}})
	e.tb.put(apiTorrent{ID: 2, Hash: newer, Name: "Newer", Progress: 0.333, DownloadState: "downloading",
		Files: []apiFile{{ID: 0, Name: "Newer/n.mkv", ShortName: "n.mkv", Size: 1001}}})
	e.tb.put(apiTorrent{ID: 3, Hash: "3333333333333333333333333333333333333333", Name: "Not ours"})

	got, err := e.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `[` +
		`{"infoHash":"2222222222222222222222222222222222222222","name":"Newer","progress":0.333,"size":1001,"downloaded":333,"path":"",` +
		`"files":[{"name":"n.mkv","path":"Newer/n.mkv","size":1001,"progress":0.333}],"viewers":[],"source":"torbox"},` +
		`{"infoHash":"1111111111111111111111111111111111111111","name":"Older","progress":1,"size":103,"downloaded":103,"path":"",` +
		`"files":[{"name":"a.mkv","path":"Older/a.mkv","size":100,"progress":1},{"name":"b.srt","path":"Older/b.srt","size":3,"progress":1}],"viewers":[],"source":"torbox"}` +
		`]`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}

func TestStatsError(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 1, 1000)
	e.tb.set(func(f *fakeTorbox) { f.listErr = "RATE_LIMIT_EXCEEDED" })
	if _, err := e.store.Stats(context.Background()); err == nil || !strings.Contains(err.Error(), "RATE_LIMIT_EXCEEDED") {
		t.Fatalf("err = %v", err)
	}
}
