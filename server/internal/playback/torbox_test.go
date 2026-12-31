package playback

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	torboxKey = "TORBOX-SECRET-KEY"
	upperHash = "ABCDEF1234567890abcdef1234567890abcdef12"
	lowerHash = "abcdef1234567890abcdef1234567890abcdef12"
	localURL  = "https://192-168-1-10.local-ip.medicmobile.org:3443"
)

var (
	_ TorboxPlayer = (*torboxstore.Store)(nil)
	_ TorboxAdmin  = (*torboxstore.Store)(nil)
)

// --- FindFile ----------------------------------------------------------------

func TestFindFile(t *testing.T) {
	file := func(id int64, name string, size int64) torbox.File {
		return torbox.File{ID: id, Name: name, ShortName: name[strings.LastIndexByte(name, '/')+1:], Size: size}
	}
	for _, tc := range []struct {
		name  string
		files []torbox.File
		size  int64
		want  int64 // -1: no match
	}{
		{"matches exact path", []torbox.File{file(1, movieName+"/sample.mkv", 1024), file(2, moviePath, 1024)}, -1, 2},
		{"exact path first", []torbox.File{file(1, "x/"+moviePath, 1024), file(2, moviePath, 1024)}, -1, 2},
		{"matches when TorBox adds a root folder", []torbox.File{file(3, "x/"+moviePath, 1024)}, -1, 3},
		{"suffix must follow a slash", []torbox.File{file(3, "x"+moviePath, 1024)}, 1, -1}, // size 1 rules out the base name
		{"matches file by basename and size", []torbox.File{file(4, "Renamed/The.Movie.2026.mkv", 1024)}, 1024, 4},
		{"basename with any size", []torbox.File{file(4, "Renamed/The.Movie.2026.mkv", 999)}, -1, 4},
		{"returns null on size mismatch", []torbox.File{file(4, "Renamed/The.Movie.2026.mkv", 999)}, 1024, -1},
		{"returns null when nothing matches", []torbox.File{file(5, "Other/other.mkv", 1024)}, -1, -1},
		{"empty", nil, -1, -1},
	} {
		got := FindFile(tc.files, moviePath, tc.size)
		if (got == nil) != (tc.want == -1) || (got != nil && got.ID != tc.want) {
			t.Errorf("%s: got %+v; want id %d", tc.name, got, tc.want)
		}
	}
}

// --- ClientIP ----------------------------------------------------------------

func TestClientIP(t *testing.T) {
	for _, tc := range []struct{ xff, remote, want string }{
		{"1.2.3.4, 10.0.0.1", "192.0.2.1:1234", "1.2.3.4"},
		{" 1.2.3.4 ", "192.0.2.1:1234", "1.2.3.4"},
		{"", "192.0.2.1:1234", "192.0.2.1"},
		{" , 1.2.3.4", "192.0.2.1:1234", "192.0.2.1"},
		{"", "[2001:db8::1]:443", "2001:db8::1"},
		{"", "192.0.2.7", "192.0.2.7"},
		{"", "", ""},
		{"", "not an address", ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientIP(r); got != tc.want {
			t.Errorf("ClientIP(xff %q, remote %q) = %q; want %q", tc.xff, tc.remote, got, tc.want)
		}
	}
}

// --- TorBox GET --------------------------------------------------------------

type fakePlayer struct {
	mu      sync.Mutex
	tor     *torbox.Torrent
	queued  int64 // when tor is nil; 0 means not on the account
	err     error
	keyErr  error
	calls   []string // "<infoHash>/<sourceID>", with "/lookup" when uploading is not allowed
	onEnter func()
	// lastVideos are the SetLastVideo calls, "<infoHash> <video id>".
	lastVideos   []string
	lastVideoErr error
}

func (f *fakePlayer) Ensure(_ context.Context, infoHash, sourceID string, allowUpload bool) (torboxstore.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onEnter != nil {
		f.onEnter()
	}
	call := infoHash + "/" + sourceID
	if !allowUpload {
		call += "/lookup"
	}
	f.calls = append(f.calls, call)
	return torboxstore.Result{Torrent: f.tor, QueuedID: f.queued}, f.err
}

func (f *fakePlayer) SetLastVideo(_ context.Context, infoHash, videoID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastVideos = append(f.lastVideos, infoHash+" "+videoID)
	return f.lastVideoErr
}

func (f *fakePlayer) APIKey(context.Context) (string, error) {
	if f.keyErr != nil {
		return "", f.keyErr
	}
	return torboxKey, nil
}

func (f *fakePlayer) ensureCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakeCDN answers TorBox's requestdl.
type fakeCDN struct {
	mu      sync.Mutex
	queries []url.Values
	fail    bool
}

func (f *fakeCDN) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/v1/api/torrents/requestdl" {
		http.NotFound(w, r)
		return
	}
	f.queries = append(f.queries, r.URL.Query())
	if f.fail {
		_, _ = w.Write([]byte(`{"success":false,"error":"DATABASE_ERROR","detail":"boom"}`))
		return
	}
	_, _ = w.Write([]byte(`{"success":true,"data":"https://cdn.torbox/x"}`))
}

func (f *fakeCDN) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

func finishedTorrent() *torbox.Torrent {
	return &torbox.Torrent{
		ID: 42, Hash: lowerHash, Name: movieName, DownloadFinished: true, Progress: 1, DownloadState: "uploading",
		Files: []torbox.File{{ID: 3, Name: moviePath, ShortName: "The.Movie.2026.mkv", Size: 1024}},
	}
}

type tbRig struct {
	db  *sql.DB
	r   chi.Router
	src *fakeSource
	tp  *fakePlayer
	cdn *fakeCDN
}

func newTorboxRig(t *testing.T, src TorrentSource) *tbRig {
	t.Helper()
	d := dbtest.Fixture(t)
	if _, err := d.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, torboxKey); err != nil {
		t.Fatal(err)
	}
	cdn := &fakeCDN{}
	srv := httptest.NewServer(cdn)
	t.Cleanup(srv.Close)
	fs, _ := src.(*fakeSource)
	if src == nil {
		fs = &fakeSource{err: errors.New("GetOrAdd must not be called in TorBox mode")}
		src = fs
	}
	users := &user.Store{DB: d}
	tp := &fakePlayer{tor: finishedTorrent()}
	p := newPlayer(PlayDeps{
		Auth:         &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Config:       &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torrents:     src,
		Torbox:       tp,
		TorboxClient: &torbox.Client{BaseURL: srv.URL},
	})
	g := &tbRig{db: d, r: chi.NewRouter(), src: fs, tp: tp, cdn: cdn}
	g.r.Route("/api", p.routes)
	return g
}

func (g *tbRig) do(method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	g.r.ServeHTTP(w, req)
	return w
}

func TestTorboxRedirectsToCDNWhenFinished(t *testing.T) {
	g := newTorboxRig(t, nil)
	w := g.do("GET", streamURL(aliceToken, nil), map[string]string{"X-Forwarded-For": "1.2.3.4, 10.0.0.1"})
	if w.Code != 302 || w.Header().Get("Location") != "https://cdn.torbox/x" {
		t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	if len(g.cdn.queries) != 1 {
		t.Fatalf("requestdl calls = %d", len(g.cdn.queries))
	}
	q := g.cdn.queries[0]
	if q.Get("token") != torboxKey || q.Get("torrent_id") != "42" || q.Get("file_id") != "3" || q.Get("user_ip") != "1.2.3.4" {
		t.Fatalf("requestdl query = %v", q)
	}
	if len(g.tp.calls) != 1 || g.tp.calls[0] != lowerHash+"/"+sourceID {
		t.Fatalf("Ensure calls = %v", g.tp.calls)
	}
	if n := g.src.getOrAddCalls(); n != 0 {
		t.Fatalf("GetOrAdd called %d times", n)
	}
}

func TestTorboxUsesRemoteAddrWithoutForwardedFor(t *testing.T) {
	g := newTorboxRig(t, nil)
	if w := g.do("GET", streamURL(aliceToken, nil), nil); w.Code != 302 {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	if ip := g.cdn.queries[0].Get("user_ip"); ip != "192.0.2.1" { // httptest's RemoteAddr
		t.Fatalf("user_ip = %q", ip)
	}
}

func TestTorboxRedirectsToPlaceholderWhileDownloading(t *testing.T) {
	g := newTorboxRig(t, nil)
	g.tp.tor = &torbox.Torrent{ID: 42, Name: movieName, Progress: 0.3, DownloadState: "downloading", Files: []torbox.File{}}
	w := g.do("GET", streamURL(aliceToken, nil), nil)
	if w.Code != 302 || w.Header().Get("Location") != localURL+"/torbox-downloading.mp4" {
		t.Fatalf("got %d %v", w.Code, w.Header())
	}
	if g.cdn.count() != 0 {
		t.Fatal("requestdl was called")
	}

	// The remote URL is used when the request came in on its host.
	if _, err := g.db.Exec(`UPDATE configuration SET remote_url = 'https://addon.example.com'`); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "https://addon.example.com"+streamURL(aliceToken, nil), nil)
	g.r.ServeHTTP(w, req)
	if w.Code != 302 || w.Header().Get("Location") != "https://addon.example.com/torbox-downloading.mp4" {
		t.Fatalf("remote: got %d %v", w.Code, w.Header())
	}
}

func TestTorboxFailedDownloadIs502(t *testing.T) {
	g := newTorboxRig(t, nil)
	for _, state := range []string{"failed (no seeds)", "Error", "ERROR: stalled"} {
		g.tp.tor = &torbox.Torrent{ID: 42, Name: movieName, DownloadState: state, Files: []torbox.File{}}
		w := g.do("GET", streamURL(aliceToken, nil), nil)
		want := `TorBox could not download "` + movieName + `": ` + state
		if w.Code != 502 || w.Body.String() != want {
			t.Errorf("%s: got %d %q", state, w.Code, w.Body)
		}
	}
	// A state that merely contains "failed" is not a failure.
	g.tp.tor = &torbox.Torrent{ID: 42, Name: movieName, DownloadState: "stalled (failed peers)", Files: []torbox.File{}}
	if w := g.do("GET", streamURL(aliceToken, nil), nil); w.Code != 302 {
		t.Errorf("not failed: got %d %q", w.Code, w.Body)
	}
}

func TestTorboxNoMatchingFileIs404(t *testing.T) {
	g := newTorboxRig(t, nil)
	g.tp.tor = finishedTorrent()
	g.tp.tor.Files = []torbox.File{{ID: 9, Name: "Other/other.mkv", ShortName: "other.mkv", Size: 5}}
	w := g.do("GET", streamURL(aliceToken, nil), nil)
	want := `Could not find requested file "` + moviePath + `" in torrent "` + movieName + `" (` + upperHash + `)`
	if w.Code != 404 || w.Body.String() != want {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	if g.cdn.count() != 0 {
		t.Fatal("requestdl was called")
	}
}

func TestTorboxRecordsViewBeforeEnsure(t *testing.T) {
	g := newTorboxRig(t, nil)
	var viewsAtEnsure int
	g.tp.onEnter = func() {
		g.src.mu.Lock()
		viewsAtEnsure = len(g.src.views)
		g.src.mu.Unlock()
	}
	g.tp.err = httpx.Errorf(502, "TorBox down")
	w := g.do("GET", streamURL(aliceToken, nil), nil)
	if w.Code != 502 || w.Body.String() != "TorBox down" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	if viewsAtEnsure != 1 || len(g.src.views) != 1 || g.src.views[0] != "2/"+lowerHash {
		t.Fatalf("views = %v (at Ensure: %d)", g.src.views, viewsAtEnsure)
	}

	// A failed view record stops the request before TorBox is asked.
	g.tp.err = nil
	g.src.viewErr = errors.New("db locked")
	if w := g.do("GET", streamURL(aliceToken, nil), nil); w.Code != 500 {
		t.Fatalf("view error: got %d", w.Code)
	}
	if n := g.tp.ensureCalls(); n != 1 {
		t.Fatalf("Ensure calls = %d", n)
	}
}

func TestTorboxRecordsViewInDatabase(t *testing.T) {
	g := newStoreRig(t)
	if _, err := g.db.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, torboxKey); err != nil {
		t.Fatal(err)
	}
	users := &user.Store{DB: g.db}
	tp := &fakePlayer{tor: &torbox.Torrent{ID: 42, Name: movieName, DownloadState: "downloading", Files: []torbox.File{}}}
	p := newPlayer(PlayDeps{
		Auth:         &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: g.db}},
		Config:       &config.Store{DB: g.db, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torrents:     g.store,
		Torbox:       tp,
		TorboxClient: &torbox.Client{BaseURL: "http://127.0.0.1:1"},
	})
	r := chi.NewRouter()
	r.Route("/api", p.routes)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", streamURL(aliceToken, nil), nil))
	if w.Code != 302 {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	if n := g.count(t, `SELECT count(*) FROM users_torrents WHERE user_id = 2 AND torrent_info_hash = '`+lowerHash+`'`); n != 1 {
		t.Fatalf("views = %d", n)
	}
	if n := len(g.store.Engine.List()); n != 0 {
		t.Fatalf("engine has %d torrents", n)
	}
	if n := g.nc.downloads.Load(); n != 0 {
		t.Fatalf("nCore downloads = %d", n)
	}
}

func TestTorboxNeverExposesKey(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	g := newTorboxRig(t, nil)
	g.tp.tor = &torbox.Torrent{ID: 42, Name: movieName, DownloadState: "downloading", Files: []torbox.File{}}
	w := g.do("GET", streamURL(aliceToken, nil), nil)
	if strings.Contains(w.Header().Get("Location"), torboxKey) || strings.Contains(w.Body.String(), torboxKey) {
		t.Fatalf("placeholder exposes the key: %v %q", w.Header(), w.Body)
	}

	// The CDN redirect has no body that could echo the link.
	g.tp.tor = finishedTorrent()
	w = g.do("GET", streamURL(aliceToken, nil), nil)
	if w.Code != 302 || w.Body.Len() != 0 {
		t.Fatalf("CDN redirect: got %d %q", w.Code, w.Body)
	}

	// A failing requestdl (its URL carries the key) is neither returned nor logged.
	g.cdn.fail = true
	w = g.do("GET", streamURL(aliceToken, nil), nil)
	if w.Code != 502 || strings.Contains(w.Body.String(), torboxKey) {
		t.Fatalf("requestdl failure: got %d %q", w.Code, w.Body)
	}
	if strings.Contains(logs.String(), torboxKey) {
		t.Fatalf("logs contain the key: %s", logs.String())
	}
}

func TestTorboxMissingKeyIs500(t *testing.T) {
	g := newTorboxRig(t, nil)
	g.tp.keyErr = httpx.Errorf(500, "TorBox is selected but no API key is configured.")
	w := g.do("GET", streamURL(aliceToken, nil), nil)
	if w.Code != 500 || w.Body.String() != "TorBox is selected but no API key is configured." {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestTorboxHeadDoesNotUpload(t *testing.T) {
	src := &fakeSource{err: errors.New("HEAD must not add"), sizes: map[string]int64{moviePath: 1024}}
	g := newTorboxRig(t, src)
	w := g.do("HEAD", streamURL(aliceToken, nil), nil)
	if w.Code != 200 || w.Header().Get("Content-Length") != "1024" {
		t.Fatalf("got %d %v", w.Code, w.Header())
	}
	if n := g.tp.ensureCalls(); n != 0 {
		t.Fatalf("Ensure called %d times", n)
	}
	if len(src.sizeCalls) != 1 {
		t.Fatalf("FileSizes calls = %v", src.sizeCalls)
	}
}

func TestTorboxLogsTimings(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	g := newTorboxRig(t, nil)
	w := g.do("GET", streamURL(aliceToken, nil), map[string]string{"Range": "bytes=1000-"})
	if w.Code != 302 {
		t.Fatalf("got %d", w.Code)
	}
	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, `msg="TorBox playback"`) {
			line = l
		}
	}
	for _, want := range []string{"level=INFO", "ensure_ms=", "link_ms=", `range="bytes=1000-"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q lacks %s", line, want)
		}
	}
	for _, secret := range []string{torboxKey, "cdn.torbox", aliceToken} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
}

func TestTorboxStoresTheLastVideoAfterEnsure(t *testing.T) {
	g := newTorboxRig(t, nil)
	g.tp.tor = finishedTorrent()
	g.do("GET", streamURL(aliceToken, nil), nil)
	if want := lowerHash + " tt1234567"; len(g.tp.lastVideos) != 1 || g.tp.lastVideos[0] != want {
		t.Fatalf("lastVideos = %v", g.tp.lastVideos)
	}
	// A failing Ensure stores nothing, and a failing store does not fail the play.
	g2 := newTorboxRig(t, nil)
	g2.tp.err = httpx.Errorf(502, "TorBox down")
	g2.do("GET", streamURL(aliceToken, nil), nil)
	if len(g2.tp.lastVideos) != 0 {
		t.Fatalf("stored after a failed Ensure: %v", g2.tp.lastVideos)
	}
	g3 := newTorboxRig(t, nil)
	g3.tp.tor = finishedTorrent()
	g3.tp.lastVideoErr = errors.New("db locked")
	if w := g3.do("GET", streamURL(aliceToken, nil), nil); w.Code != 302 {
		t.Fatalf("got %d", w.Code)
	}
}
