package stream

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	aliceAPIToken = "aliceapitoken0000000000000000000"
	testHash      = "abcdef1234567890abcdef1234567890abcdef12"
	fixtureLocal  = "https://192-168-1-10.local-ip.medicmobile.org:3443"
)

type searchCall struct {
	by, query       string
	typ             media.Type
	season, episode string
}

type fakeSearcher struct {
	mu       sync.Mutex
	byIMDb   []*ncore.Torrent
	imdbErr  error
	byTitle  []*ncore.Torrent
	titleErr error
	calls    []searchCall
}

func (f *fakeSearcher) SearchByIMDb(_ context.Context, id string, t media.Type, season, episode string) ([]*ncore.Torrent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, searchCall{"imdb", id, t, season, episode})
	return f.byIMDb, f.imdbErr
}

func (f *fakeSearcher) SearchByTitle(_ context.Context, title string, t media.Type, season, episode string) ([]*ncore.Torrent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, searchCall{"title", title, t, season, episode})
	return f.byTitle, f.titleErr
}

type fakeTorbox struct {
	mu          sync.Mutex
	cached      map[string]bool
	cachedErr   error
	finished    map[string]bool
	finishedErr error
	cachedCalls [][]string
	keys        []string
	finCalls    int
}

func (f *fakeTorbox) CheckCached(_ context.Context, key string, hashes []string) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cachedCalls = append(f.cachedCalls, hashes)
	f.keys = append(f.keys, key)
	if f.cachedErr != nil {
		return nil, f.cachedErr
	}
	return f.cached, nil
}

func (f *fakeTorbox) FinishedHashes(_ context.Context, key string) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finCalls++
	f.keys = append(f.keys, key)
	if f.finishedErr != nil {
		return nil, f.finishedErr
	}
	return f.finished, nil
}

type fakeMeta struct {
	name  string
	err   error
	calls []string
}

func (f *fakeMeta) Name(_ context.Context, t media.Type, id string) (string, error) {
	f.calls = append(f.calls, string(t)+"/"+id)
	return f.name, f.err
}

type rig struct {
	db   *sql.DB
	r    chi.Router
	s    *fakeSearcher
	tb   *fakeTorbox
	meta *fakeMeta
}

func newRig(t *testing.T, d *sql.DB) *rig {
	t.Helper()
	users := &user.Store{DB: d}
	a := &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}}
	store := &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	g := &rig{db: d, s: &fakeSearcher{}, tb: &fakeTorbox{}, meta: &fakeMeta{err: errors.New("no meta")}}
	g.r = chi.NewRouter()
	g.r.Route("/api", Routes(a, store, g.s, g.tb, g.meta))
	return g
}

func (g *rig) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func (g *rig) torboxMode(t *testing.T) {
	t.Helper()
	if _, err := g.db.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = 'K'`); err != nil {
		t.Fatal(err)
	}
}

type listBody struct {
	Streams []struct {
		InfoHash    *string `json:"infoHash"`
		FileIdx     *int    `json:"fileIdx"`
		Description string  `json:"description"`
		URL         string  `json:"url"`
		Name        string  `json:"name"`
	} `json:"streams"`
}

func decode(t *testing.T, w *httptest.ResponseRecorder) listBody {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %q", w.Code, w.Body)
	}
	var b listBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// tsMovie is the torrent of the TS "valid request" case.
func tsMovie() *ncore.Torrent {
	return &ncore.Torrent{
		SourceID: "1234567", Name: "The.Movie.2026.1080p.BluRay.x264", InfoHash: testHash,
		ReleaseName: "The.Movie.2026.1080p.BluRay.x264", Category: "hd_hun", Seeders: 100,
		Files: []torrentfile.File{{
			Name:   "The.Movie.2026.1080p.BluRay.x264.mkv",
			Path:   "The.Movie.2026.1080p.BluRay.x264/The.Movie.2026.1080p.BluRay.x264.mkv",
			Length: 1234567890,
		}},
	}
}

func TestListBadToken(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	w := g.get("/api/auth/invalidToken/stream/movie/tt1234567")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", w.Code)
	}
	if len(g.s.calls) != 0 {
		t.Fatal("searched")
	}
}

func TestListConfigMissing(t *testing.T) {
	d := dbtest.Memory(t)
	u, err := (&user.Store{DB: d}).Create(context.Background(), d, user.NewUser{
		Profile:  user.Profile{Username: "bob", PreferredLanguage: user.LanguageEN, PreferredResolutions: []user.Resolution{user.R1080P}},
		Password: "pw",
	}, user.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, d)
	w := g.get("/api/auth/" + u.Token + "/stream/movie/tt1234567")
	if w.Code != 500 || w.Body.String() != "Addon configuration is missing." {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestListValidRequest(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.s.byIMDb = []*ncore.Torrent{tsMovie()}
	w := g.get("/api/auth/" + aliceAPIToken + "/stream/movie/tt1234567")
	if w.Code != 200 {
		t.Fatalf("status %d %q", w.Code, w.Body)
	}
	var got, want any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"streams":[{
		"behaviorHints":{"bingeGroup":"stremio-ncore-addon/ncore/1234567","filename":"The.Movie.2026.1080p.BluRay.x264.mkv","notWebReady":true,"videoSize":1234567890},
		"description":"⭐️ Recommended\n🇭🇺 | HD (1080P) | 1.15 GiB\nThe.Movie.2026.1080p.BluRay.x264.mkv\n⬆️ 100",
		"fileIdx":0,
		"infoHash":"abcdef1234567890abcdef1234567890abcdef12",
		"name":"stremio-ncore-addon",
		"url":"` + fixtureLocal + `/api/auth/` + aliceAPIToken + `/stream?type=movie&imdbId=tt1234567&torrentSourceId=1234567&infoHash=abcdef1234567890abcdef1234567890abcdef12&filePath=The.Movie.2026.1080p.BluRay.x264%2FThe.Movie.2026.1080p.BluRay.x264.mkv"
	}]}`
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("got  %s\nwant %s", gb, wb)
	}
	if !slices.Equal(g.s.calls, []searchCall{{"imdb", "tt1234567", media.Movie, "", ""}}) {
		t.Fatalf("calls %+v", g.s.calls)
	}
	if len(g.tb.keys) != 0 {
		t.Fatal("torbox called in local mode")
	}
}

func TestListJSONSuffix(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.s.byIMDb = []*ncore.Torrent{tsMovie()}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567.json"))
	if len(b.Streams) != 1 || g.s.calls[0].query != "tt1234567" {
		t.Fatalf("%+v %+v", b, g.s.calls)
	}
	if !strings.Contains(b.Streams[0].URL, "imdbId=tt1234567&") {
		t.Fatal(b.Streams[0].URL)
	}
}

func TestListSeriesSeasonEpisode(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	pack := &ncore.Torrent{
		SourceID: "9", Name: "Show.S02.1080p", InfoHash: testHash, Category: "hdser", Seeders: 5,
		Files: []torrentfile.File{
			{Name: "Show.S02E01.1080p.mkv", Path: "Show.S02.1080p/Show.S02E01.1080p.mkv", Length: 900},
			{Name: "Show.S02E03.1080p.mkv", Path: "Show.S02.1080p/Show.S02E03.1080p.mkv", Length: 800},
		},
	}
	g.s.byIMDb = []*ncore.Torrent{pack}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/series/tt1:2:3.json"))
	if !slices.Equal(g.s.calls, []searchCall{{"imdb", "tt1", media.Series, "2", "3"}}) {
		t.Fatalf("calls %+v", g.s.calls)
	}
	if len(b.Streams) != 1 || b.Streams[0].FileIdx == nil || *b.Streams[0].FileIdx != 1 {
		t.Fatalf("%+v", b)
	}
	if !strings.Contains(b.Streams[0].URL, "type=series&imdbId=tt1&") {
		t.Fatal(b.Streams[0].URL)
	}

	// An episode the pack does not have: filtered out, title search tried.
	g.s.calls = nil
	b = decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/series/tt1:2:7.json"))
	if len(b.Streams) != 0 || len(g.meta.calls) != 1 || g.meta.calls[0] != "series/tt1" {
		t.Fatalf("%+v meta %v", b, g.meta.calls)
	}
}

func TestListValidation(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	for _, p := range []string{"show/tt1", "movie/tt12abc", "movie/1234567", "movie/tt1:2", "movie/tt1.jsonx"} {
		w := g.get("/api/auth/" + aliceAPIToken + "/stream/" + p)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d %q", p, w.Code, w.Body)
		}
	}
	if len(g.s.calls) != 0 {
		t.Fatal("searched")
	}
}

func TestListTitleFallback(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.s.byIMDb = []*ncore.Torrent{{SourceID: "1", InfoHash: "00", Category: "hd"}} // no files: filtered out
	g.meta.name, g.meta.err = "The Movie", nil
	spec := tsMovie()
	spec.IsSpeculated = true // what ncore.Client.SearchByTitle returns
	g.s.byTitle = []*ncore.Torrent{spec}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	want := []searchCall{{"imdb", "tt1234567", media.Movie, "", ""}, {"title", "The Movie", media.Movie, "", ""}}
	if !slices.Equal(g.s.calls, want) || len(b.Streams) != 1 ||
		!strings.HasPrefix(b.Streams[0].Description, "⚠️ Speculated source ⚠️\n") || strings.Contains(b.Streams[0].Description, "Recommended") {
		t.Fatalf("calls %+v body %+v", g.s.calls, b)
	}
	if !slices.Equal(g.meta.calls, []string{"movie/tt1234567"}) {
		t.Fatal(g.meta.calls)
	}
}

func TestListTitleFallbackFailuresTolerated(t *testing.T) {
	// Cinemeta fails: no title search, empty list.
	g := newRig(t, dbtest.Fixture(t))
	w := g.get("/api/auth/" + aliceAPIToken + "/stream/movie/tt1234567")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"streams":[]}` {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if len(g.s.calls) != 1 {
		t.Fatalf("calls %+v", g.s.calls)
	}

	// Title search fails: empty list.
	g = newRig(t, dbtest.Fixture(t))
	g.meta.name, g.meta.err = "The Movie", nil
	g.s.byTitle, g.s.titleErr = []*ncore.Torrent{tsMovie()}, errors.New("boom")
	w = g.get("/api/auth/" + aliceAPIToken + "/stream/movie/tt1234567")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"streams":[]}` {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if len(g.s.calls) != 2 {
		t.Fatalf("calls %+v", g.s.calls)
	}
}

func TestSearchLoginFailure(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.s.imdbErr = httpx.Internal("Failed to get cookies from nCore", errors.New("nCore login: no pass cookie found (status 200)"))
	w := g.get("/api/auth/" + aliceAPIToken + "/stream/movie/tt1234567")
	if w.Code != 500 || w.Body.String() != "Failed to get cookies from nCore" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestEmptyStreamsIsArray(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.meta.name, g.meta.err = "x", nil
	w := g.get("/api/auth/" + aliceAPIToken + "/stream/movie/tt1234567")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"streams":[]}` {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatal(ct)
	}
}

func TestListFirstStreamRecommended(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	a, b := tsMovie(), tsMovie()
	b.SourceID = "2"
	g.s.byIMDb = []*ncore.Torrent{a, b}
	body := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if len(body.Streams) != 2 || !strings.HasPrefix(body.Streams[0].Description, "⭐️ Recommended\n") ||
		strings.Contains(body.Streams[1].Description, "Recommended") {
		t.Fatalf("%+v", body)
	}
}

// The five TorBox-mode list cases of stream.routes.test.ts.

func torboxRig(t *testing.T) *rig {
	g := newRig(t, dbtest.Fixture(t))
	g.torboxMode(t)
	m := tsMovie()
	m.Files[0].Length = 1024
	g.s.byIMDb = []*ncore.Torrent{m}
	return g
}

func TestTorboxLabelsCached(t *testing.T) {
	g := torboxRig(t)
	g.tb.cached = map[string]bool{testHash: true}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if len(b.Streams) != 1 || b.Streams[0].InfoHash != nil || !strings.Contains(b.Streams[0].Description, "⚡ TorBox") ||
		strings.Contains(b.Streams[0].URL, "K&") {
		t.Fatalf("%+v", b)
	}
	if len(g.tb.cachedCalls) != 1 || !slices.Equal(g.tb.cachedCalls[0], []string{testHash}) || g.tb.keys[0] != "K" {
		t.Fatalf("cached calls %+v keys %v", g.tb.cachedCalls, g.tb.keys)
	}
}

func TestTorboxCachedRanksFirst(t *testing.T) {
	g := torboxRig(t)
	second := tsMovie()
	second.SourceID, second.InfoHash = "7654321", "1111111111111111111111111111111111111111"
	g.s.byIMDb = append(g.s.byIMDb, second)
	g.tb.cached = map[string]bool{second.InfoHash: true}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if len(b.Streams) != 2 || !strings.Contains(b.Streams[0].URL, "torrentSourceId=7654321") ||
		!strings.HasPrefix(b.Streams[0].Description, "⚡ TorBox\n⭐️ Recommended\n") ||
		!strings.HasPrefix(b.Streams[1].Description, "⏳") {
		t.Fatalf("%+v", b)
	}
}

func TestTorboxLabelsFinished(t *testing.T) {
	g := torboxRig(t)
	g.tb.cached = map[string]bool{}
	g.tb.finished = map[string]bool{testHash: true}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if !strings.Contains(b.Streams[0].Description, "⚡ TorBox") {
		t.Fatalf("%+v", b)
	}
	if g.tb.finCalls != 1 || !slices.Equal(g.tb.keys, []string{"K", "K"}) {
		t.Fatalf("fin %d keys %v", g.tb.finCalls, g.tb.keys)
	}
}

func TestTorboxAccountLookupFails(t *testing.T) {
	g := torboxRig(t)
	g.tb.cached = map[string]bool{testHash: true}
	g.tb.finishedErr = errors.New("down")
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if !strings.Contains(b.Streams[0].Description, "⚡ TorBox") {
		t.Fatalf("%+v", b)
	}
}

func TestTorboxCheckCachedFails(t *testing.T) {
	g := torboxRig(t)
	g.tb.cachedErr = errors.New("down")
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if len(b.Streams) != 1 || !strings.Contains(b.Streams[0].Description, "⏳ Downloads on TorBox first") {
		t.Fatalf("%+v", b)
	}
	if !strings.Contains(logs.String(), "level=WARN msg=\"Failed to check TorBox availability\" error=down") {
		t.Fatalf("logs %q", logs.String())
	}
}

func TestTorboxLocalModeUnchanged(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.s.byIMDb = []*ncore.Torrent{tsMovie()}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if b.Streams[0].InfoHash == nil || *b.Streams[0].InfoHash != testHash {
		t.Fatalf("%+v", b)
	}
	if len(g.tb.cachedCalls) != 0 || g.tb.finCalls != 0 {
		t.Fatal("torbox called")
	}
}

func TestTorboxUppercaseHashMatches(t *testing.T) {
	g := torboxRig(t)
	g.s.byIMDb[0].InfoHash = strings.ToUpper(testHash)
	g.tb.cached = map[string]bool{testHash: true}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	if !strings.Contains(b.Streams[0].Description, "⚡ TorBox") {
		t.Fatalf("%+v", b)
	}
}

func TestRequestBaseRemoteHost(t *testing.T) {
	remote := "https://addon.example.com"
	c := &config.Config{RemoteURL: &remote, LocalURL: fixtureLocal}
	r := httptest.NewRequest("GET", "http://addon.example.com/api/x", nil)
	if got := RequestBase(r, c); got != remote {
		t.Fatal(got)
	}
	// Host includes the port: a different port is a different host.
	r = httptest.NewRequest("GET", "http://addon.example.com:8443/api/x", nil)
	if got := RequestBase(r, c); got != fixtureLocal {
		t.Fatal(got)
	}
}

func TestRequestBaseNormalizesHost(t *testing.T) {
	cases := []struct {
		remote, host string
		wantRemote   bool
	}{
		{"https://MyAddon.Example.com", "myaddon.example.com", true},
		{"https://addon.example.com:443/", "addon.example.com:443", true},
		{"https://addon.example.com:443/", "addon.example.com", true},
		{"http://addon.example.com:80", "addon.example.com", true},
		{"https://addon.example.com", "ADDON.example.com:443", true},
		{"https://addon.example.com", "addon.example.com:8443", false},
		{"https://addon.example.com:443/", "addon.example.com:80", false},
	}
	for _, tc := range cases {
		remote := tc.remote
		c := &config.Config{RemoteURL: &remote, LocalURL: fixtureLocal}
		r := httptest.NewRequest("GET", "/api/x", nil)
		r.Host = tc.host
		want := fixtureLocal
		if tc.wantRemote {
			want = remote
		}
		if got := RequestBase(r, c); got != want {
			t.Errorf("remote %q host %q: got %q, want %q", tc.remote, tc.host, got, want)
		}
	}
}

func TestRequestBaseLocal(t *testing.T) {
	r := httptest.NewRequest("GET", "http://192-168-1-10.local-ip.medicmobile.org:3443/api/x", nil)
	if got := RequestBase(r, &config.Config{LocalURL: fixtureLocal}); got != fixtureLocal {
		t.Fatal(got)
	}
	remote := "https://addon.example.com"
	if got := RequestBase(r, &config.Config{RemoteURL: &remote, LocalURL: fixtureLocal}); got != fixtureLocal {
		t.Fatal(got)
	}
}

func TestListUsesRemoteURLForRemoteHost(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	if _, err := g.db.Exec(`UPDATE configuration SET remote_url = 'https://addon.example.com'`); err != nil {
		t.Fatal(err)
	}
	g.s.byIMDb = []*ncore.Torrent{tsMovie()}
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, httptest.NewRequest("GET", "https://addon.example.com/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567", nil))
	b := decode(t, w)
	if !strings.HasPrefix(b.Streams[0].URL, "https://addon.example.com/api/auth/") {
		t.Fatal(b.Streams[0].URL)
	}
}

func TestListPercentEncodedIMDbID(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	pack := &ncore.Torrent{
		SourceID: "9", Name: "Show.S02.1080p", InfoHash: testHash, Category: "hdser", Seeders: 5,
		Files: []torrentfile.File{
			{Name: "Show.S02E01.1080p.mkv", Path: "Show.S02.1080p/Show.S02E01.1080p.mkv", Length: 900},
			{Name: "Show.S02E03.1080p.mkv", Path: "Show.S02.1080p/Show.S02E03.1080p.mkv", Length: 800},
		},
	}
	g.s.byIMDb = []*ncore.Torrent{pack}
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/series/tt1%3A2%3A3.json"))
	if !slices.Equal(g.s.calls, []searchCall{{"imdb", "tt1", media.Series, "2", "3"}}) {
		t.Fatalf("calls %+v", g.s.calls)
	}
	if len(b.Streams) != 1 || *b.Streams[0].FileIdx != 1 {
		t.Fatalf("%+v", b)
	}

	g.s.calls = nil
	g.s.byIMDb = []*ncore.Torrent{tsMovie()}
	b = decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/m%6Fvie/tt1234567%2Ejson"))
	if !slices.Equal(g.s.calls, []searchCall{{"imdb", "tt1234567", media.Movie, "", ""}}) || len(b.Streams) != 1 {
		t.Fatalf("calls %+v body %+v", g.s.calls, b)
	}
}

func TestListMalformedEscape(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	// net/http rejects malformed escapes before routing, so build the URL by hand.
	r := httptest.NewRequest("GET", "/", nil)
	r.URL.Path = "/api/auth/" + aliceAPIToken + "/stream/movie/tt1%ZZ"
	r.URL.RawPath = r.URL.Path
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || w.Body.String() != "Invalid IMDb ID" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	if len(g.s.calls) != 0 {
		t.Fatal("searched")
	}
}

func TestListPassesSeasonEpisodeToTitleSearch(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.meta.name, g.meta.err = "The Show", nil
	b := decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/series/tt1:2:3"))
	want := []searchCall{{"imdb", "tt1", media.Series, "2", "3"}, {"title", "The Show", media.Series, "2", "3"}}
	if !slices.Equal(g.s.calls, want) || len(b.Streams) != 0 {
		t.Fatalf("calls %+v body %+v", g.s.calls, b)
	}
}

func TestListLogsTimings(t *testing.T) {
	g := newRig(t, dbtest.Fixture(t))
	g.s.byIMDb = []*ncore.Torrent{tsMovie()}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	decode(t, g.get("/api/auth/"+aliceAPIToken+"/stream/movie/tt1234567"))
	line := ""
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, `msg="Stream list"`) {
			line = l
		}
	}
	for _, key := range []string{"level=INFO", "total_ms=", "ncore_ms=", "torbox_ms=", "streams=1"} {
		if !strings.Contains(line, key) {
			t.Errorf("log line %q lacks %s", line, key)
		}
	}
	for _, secret := range []string{aliceAPIToken, "tt1234567"} {
		if strings.Contains(line, secret) {
			t.Errorf("log line contains %q", secret)
		}
	}
}
