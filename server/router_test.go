package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentengine"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
	"github.com/Whide1/stremio-ncore-addon/server/internal/web"
)

// testWeb stands in for the client proxy in the test routers.
var testWeb http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, testIndexHTML)
})

const testIndexHTML = `<!doctype html><title>spa</title>`

func testRouter(t *testing.T) http.Handler {
	t.Helper()
	return testRouterWith(t, nil)
}

func testRouterWith(t *testing.T, onChange func(*config.Config)) http.Handler {
	t.Helper()
	d := dbtest.Memory(t)
	users := &user.Store{DB: d}
	return newRouter(Deps{
		OnConfigChange: onChange,
		Web:            testWeb,
		Auth:           &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Users:          users,
		Config:         &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torbox:         &torbox.Client{BaseURL: "http://127.0.0.1:1"},
		Ncore:          ncore.New("http://127.0.0.1:1", "u", "p"),
		Cinemeta:       &stream.Cinemeta{BaseURL: "http://127.0.0.1:1"},
	})
}

func TestHealth(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != `{"status":"ok"}` {
		t.Errorf("body = %s", got)
	}
}

func TestStaticFilesAtRoot(t *testing.T) {
	h := testRouter(t)
	for path, typ := range map[string]string{
		"/torbox-downloading.mp4":               "video/mp4",
		"/stremio-ncore-addon-logo-rounded.png": "image/png",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != typ || rec.Body.Len() == 0 {
			t.Errorf("%s: got %d %q, %d bytes", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Errorf("HEAD %s: got %d, %d bytes", path, rec.Code, rec.Body.Len())
		}
	}
}

func TestUnknownRouteIs404(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nope", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestUnknownAPIRouteKeepsPlain404(t *testing.T) {
	h := testRouter(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/api/nope", nil))
		// Unchanged from before the SPA fallback: chi's default 404.
		if rec.Code != http.StatusNotFound || rec.Body.String() != "404 page not found\n" ||
			rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s /api/nope = %d %q %q", method, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
}

func TestSPAFallback(t *testing.T) {
	h := testRouter(t)
	for _, p := range []string{"/", "/settings", "/torrents/x"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != testIndexHTML || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s = %d %q", p, rec.Code, rec.Body)
		}
	}
}

func TestUnknownAPIPathNotProxied(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
	}))
	defer backend.Close()
	u, _ := url.Parse(backend.URL)
	d := dbtest.Fixture(t)
	users := &user.Store{DB: d}
	h := newRouter(Deps{
		Web:      web.Handler(u, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Auth:     &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Users:    users,
		Config:   &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torbox:   &torbox.Client{BaseURL: "http://127.0.0.1:1"},
		Ncore:    ncore.New("http://127.0.0.1:1", "u", "p"),
		Cinemeta: &stream.Cinemeta{BaseURL: "http://127.0.0.1:1"},
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nope", nil))
	if rec.Code != http.StatusNotFound || rec.Body.String() != "404 page not found\n" {
		t.Errorf("/api/nope = %d %q", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manifest.json", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id"`) {
		t.Errorf("/manifest.json = %d %q", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/settings", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /settings = %d, want 405", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Errorf("backend saw %v", seen)
	}
}

func TestSPADoesNotShadowRoutes(t *testing.T) {
	h := fixtureRouter(t, dbtest.Fixture(t))
	for path, want := range map[string]string{
		"/manifest.json": `"id"`,
		"/api/auth/aliceapitoken0000000000000000000/manifest.json": `Logged in as alice.`,
		"/api/health": `{"status":"ok"}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s = %d %q", path, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/torbox-downloading.mp4", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp4" {
		t.Errorf("placeholder = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// Stream and play routes answer for themselves (here 401 for a bad token).
	for _, path := range []string{
		"/api/auth/badtoken/stream/movie/tt1.json",
		"/api/auth/badtoken/stream?infoHash=abc",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Body.String() == testIndexHTML {
			t.Errorf("%s served index.html", path)
		}
	}
	// A method a route does not take is still 405, not the SPA.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/manifest.json", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /manifest.json = %d, want 405", rec.Code)
	}
}

func TestCORSPreflight(t *testing.T) {
	req := httptest.NewRequest(http.MethodOptions, "/api/users/me", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "x-custom")
	rec := httptest.NewRecorder()
	testRouter(t).ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("Allow-Origin = %q, want *", got)
	}
}

func TestIsConfigured(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config/is-configured", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"isConfigured":false}` {
		t.Errorf("body = %s", got)
	}
}

func TestSetupLoginMeEndToEnd(t *testing.T) {
	h := testRouter(t)
	do := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	setup := `{"localIp":"10.0.0.5","remoteUrl":"","deleteAfterHitnrun":{"enabled":true,"cron":"0 3 * * *"},` +
		`"downloadTarget":"local","torboxApiKey":"",` + testCleanup + `,"admin":{"username":"root","password":"root-pass",` +
		`"preferredLanguage":"en","preferredResolutions":["1080P"]}}`
	if rec := do("POST", "/api/config", setup, nil); rec.Code != http.StatusCreated {
		t.Fatalf("setup = %d %s", rec.Code, rec.Body)
	}
	rec := do("POST", "/api/login", `{"username":"root","password":"root-pass"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "session" {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie")
	}
	rec = do("GET", "/api/users/me", "", session)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"username":"root"`) {
		t.Fatalf("me = %d %s", rec.Code, rec.Body)
	}
}

func TestStreamListMounted(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/bogus/stream/series/tt1:2:3.json", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestManifestAndIssuesMounted(t *testing.T) {
	h := testRouter(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manifest.json", nil))
	if rec.Code != http.StatusInternalServerError || strings.TrimSpace(rec.Body.String()) != "Server configuration missing" {
		t.Errorf("manifest: %d %q", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config/issues", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("issues: %d", rec.Code)
	}
}

func TestHeadOnGetRoute(t *testing.T) {
	d := dbtest.Fixture(t)
	h := fixtureRouter(t, d)
	// A real server: net/http drops the body of HEAD responses.
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Head(srv.URL + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || len(body) != 0 {
		t.Fatalf("HEAD = %d, body %q", resp.StatusCode, body)
	}
}

func TestAuthenticatedManifestMounted(t *testing.T) {
	h := fixtureRouter(t, dbtest.Fixture(t))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/aliceapitoken0000000000000000000/manifest.json", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `Logged in as alice.`) {
		t.Fatalf("manifest = %d %s", rec.Code, rec.Body)
	}
}

func fixtureRouter(t *testing.T, d *sql.DB) http.Handler {
	t.Helper()
	users := &user.Store{DB: d}
	return newRouter(Deps{
		Auth:     &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Users:    users,
		Config:   &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torbox:   &torbox.Client{BaseURL: "http://127.0.0.1:1"},
		Ncore:    ncore.New("http://127.0.0.1:1", "u", "p"),
		Cinemeta: &stream.Cinemeta{BaseURL: "http://127.0.0.1:1"},
		Web:      testWeb,
	})
}

type fixedNcore struct {
	file []byte
}

func (f fixedNcore) TorrentURLByID(context.Context, string) (string, error) { return "u", nil }
func (f fixedNcore) SeedRequiredInfoHashes(context.Context) ([]string, error) {
	return nil, nil
}
func (f fixedNcore) Download(context.Context, string) ([]byte, *torrentfile.Details, error) {
	d, err := torrentfile.Parse(f.file)
	return f.file, d, err
}

// buildTorrent writes a one-file torrent's data (size bytes) into dir and
// returns the .torrent file and its info hash.
func buildTorrent(t *testing.T, dir, name string, size int) ([]byte, string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mi := metainfo.MetaInfo{InfoBytes: ib}
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mi.HashInfoBytes().HexString()
}

// engineStore returns a torrent store on d with a test engine (no network)
// downloading into dir.
func engineStore(t *testing.T, d *sql.DB, dir string, nc torrentstore.NcoreSource) *torrentstore.Store {
	t.Helper()
	store := &torrentstore.Store{DB: d, Ncore: nc, DownloadsDir: dir}
	engine, err := torrentengine.New(torrentengine.Config{
		DownloadsDir: dir, PreloadTorrent: 2, PreloadFile: 2,
		OnBitfield: store.SaveBitfield,
		NoDHT:      true, DisableTrackers: true, NoPortForwarding: true, DisableIPv6: true,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	store.Engine = engine
	return store
}

// torrentsRouter is fixtureRouter with a torrent store.
func torrentsRouter(d *sql.DB, store *torrentstore.Store) http.Handler {
	users := &user.Store{DB: d}
	conf := &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	tb := &torbox.Client{BaseURL: "http://127.0.0.1:1"}
	return newRouter(Deps{
		Auth:        &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Users:       users,
		Config:      conf,
		Torbox:      tb,
		Ncore:       ncore.New("http://127.0.0.1:1", "u", "p"),
		Cinemeta:    &stream.Cinemeta{BaseURL: "http://127.0.0.1:1"},
		Torrents:    store,
		TorboxStore: &torboxstore.Store{DB: d, Torbox: tb, Config: conf},
		Web:         testWeb,
	})
}

func TestTorrentsJSONShape(t *testing.T) {
	// A one-file torrent whose data is already on disk.
	dir := t.TempDir()
	file, infoHash := buildTorrent(t, dir, "movie.mkv", 32<<10)

	d := dbtest.Fixture(t)
	store := engineStore(t, d, dir, fixedNcore{file})
	if _, err := store.GetOrAdd(context.Background(), 1, "tt1", media.Movie, "1", infoHash); err != nil {
		t.Fatal(err)
	}

	h := torrentsRouter(d, store)
	do := func(method, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("GET", "/api/torrents", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", rec.Code)
	}
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"admin","password":"admin-pass"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "session" {
			session = c
		}
	}
	if session == nil {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}

	rec = do("GET", "/api/torrents", session)
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got) != 1 {
		t.Fatalf("torrents = %d %s", rec.Code, rec.Body)
	}
	keys := map[string]bool{}
	for k := range got[0] {
		keys[k] = true
	}
	for _, k := range []string{"infoHash", "name", "progress", "size", "downloaded", "path", "files", "viewers"} {
		if !keys[k] {
			t.Errorf("missing key %q in %s", k, rec.Body)
		}
	}
	if len(keys) != 8 {
		t.Errorf("unexpected keys in %s", rec.Body)
	}
	if got[0]["infoHash"] != infoHash || got[0]["name"] != "movie.mkv" || got[0]["size"] != float64(32<<10) {
		t.Errorf("values = %s", rec.Body)
	}
	files := got[0]["files"].([]any)
	viewers := got[0]["viewers"].([]any)
	if len(files) != 1 || len(viewers) != 1 {
		t.Fatalf("files/viewers = %s", rec.Body)
	}
	for _, k := range []string{"name", "path", "size", "progress"} {
		if _, ok := files[0].(map[string]any)[k]; !ok {
			t.Errorf("file missing %q", k)
		}
	}
	for _, k := range []string{"userId", "username", "firstWatchedAt", "lastWatchedAt"} {
		if _, ok := viewers[0].(map[string]any)[k]; !ok {
			t.Errorf("viewer missing %q", k)
		}
	}

	// DELETE /torrents/unnecessary reaches the cleanup, not {infoHash}.
	rec = do("DELETE", "/api/torrents/unnecessary", session)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"deleted"`) {
		t.Errorf("delete unnecessary = %d %s", rec.Code, rec.Body)
	}
}

type fakeApplier struct{ got []*config.Config }

func (f *fakeApplier) Apply(c *config.Config) { f.got = append(f.got, c) }

func TestSetupNotifiesConfigChange(t *testing.T) {
	var got []*config.Config
	h := testRouterWith(t, func(c *config.Config) { got = append(got, c) })
	setup := `{"localIp":"10.0.0.5","remoteUrl":"","deleteAfterHitnrun":{"enabled":true,"cron":"0 3 * * *"},` +
		`"downloadTarget":"local","torboxApiKey":"",` + testCleanup + `,"admin":{"username":"root","password":"root-pass",` +
		`"preferredLanguage":"en","preferredResolutions":["1080P"]}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(setup)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup = %d %s", rec.Code, rec.Body)
	}
	if len(got) != 1 || !got[0].DeleteAfterHitnrun || got[0].DeleteAfterHitnrunCron != "0 3 * * *" {
		t.Errorf("onChange got %+v", got)
	}
}

func TestStartupAppliesStoredConfig(t *testing.T) {
	d := dbtest.Memory(t)
	users := &user.Store{DB: d}
	cs := &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "x"}
	f := &fakeApplier{}

	// Nothing stored yet: Apply sees nil, which leaves the schedule alone.
	if err := applyStoredConfig(context.Background(), cs, f); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 1 || f.got[0] != nil {
		t.Fatalf("empty db: got %+v", f.got)
	}

	req := config.SetupRequest{Admin: user.NewUser{Username: "root", Password: "root-pass"}}
	req.LocalIP, req.DownloadTarget = "10.0.0.5", config.TargetLocal
	req.DeleteAfterHitnrun.Enabled, req.DeleteAfterHitnrun.Cron = true, "0 3 * * *"
	if err := cs.Setup(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	f.got = nil
	if err := applyStoredConfig(context.Background(), cs, f); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 1 || f.got[0] == nil || f.got[0].DeleteAfterHitnrunCron != "0 3 * * *" {
		t.Errorf("configured db: got %+v", f.got)
	}
}

// testCleanup is the torboxCleanup member of a config request.
const testCleanup = `"torboxCleanup":{"filmKeepHours":12,"seriesKeepDays":14,"queueKeepHours":24,"stopSeedingSeries":true}`
