package playback

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentengine"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	aliceToken = "aliceapitoken0000000000000000000"
	aliceID    = 2
	movieName  = "The.Movie.2026"
	moviePath  = movieName + "/The.Movie.2026.mkv"
	movieSize  = 200 << 10
	subsPath   = movieName + "/The.Movie.2026.srt"
	sourceID   = "1234567"
)

// --- ParseRange --------------------------------------------------------------

type rangeCase struct {
	Header       string `json:"header"`
	Size         int64  `json:"size"`
	Start        *int64 `json:"start"`
	End          *int64 `json:"end"`
	Status       int    `json:"status"`
	Message      string `json:"message"`
	ContentRange string `json:"contentRange"`
}

func TestParseRange(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "range-golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []rangeCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	// The brief's cases must all be in the golden.
	want := map[string]bool{"": false, "bytes=0-": false, "bytes=100-199": false, "bytes=-500": false,
		"bytes=500-": false, "bytes=0-0,5-9": false, "bytes=5000-": false, "bytes=abc": false, "items=0-1": false}
	for _, c := range cases {
		if _, ok := want[c.Header]; ok && c.Size == 1000 {
			want[c.Header] = true
		}
		start, end, err := ParseRange(c.Header, c.Size)
		if c.Start != nil {
			if err != nil || start != *c.Start || end != *c.End {
				t.Errorf("ParseRange(%q, %d) = %d, %d, %v; want %d, %d", c.Header, c.Size, start, end, err, *c.Start, *c.End)
			}
			continue
		}
		var re *RangeError
		if !errors.As(err, &re) {
			t.Errorf("ParseRange(%q, %d) = %d, %d, %v; want RangeError %q", c.Header, c.Size, start, end, err, c.Message)
			continue
		}
		var he *httpx.Error
		if !errors.As(err, &he) || he.Status != c.Status || he.Message != c.Message || err.Error() != c.Message {
			t.Errorf("ParseRange(%q, %d) error = %+v; want %d %q", c.Header, c.Size, he, c.Status, c.Message)
		}
		if got := re.ContentRange(); got != c.ContentRange {
			t.Errorf("ParseRange(%q, %d) Content-Range = %q; want %q", c.Header, c.Size, got, c.ContentRange)
		}
	}
	for h, seen := range want {
		if !seen {
			t.Errorf("golden lacks case %q", h)
		}
	}
}

// --- ContentType -------------------------------------------------------------

func TestContentType(t *testing.T) {
	for path, want := range map[string]string{
		"a/The.Movie.mkv":  "application/octet-stream", // not in Hono's table
		"a/The.Movie.mp4":  "video/mp4",
		"a/The.Movie.MP4":  "video/mp4",
		"The.Movie.avi":    "video/x-msvideo",
		"x.webm":           "video/webm",
		"x.mp3":            "audio/mpeg",
		"x.aac":            "audio/aac",
		"x.iso":            "application/octet-stream",
		"x.srt":            "application/octet-stream",
		"x.sub":            "application/octet-stream",
		"x.txt":            "text/plain; charset=utf-8",
		"x.3gp":            "video/3gpp",
		"x.unknown":        "application/octet-stream",
		"noextension":      "application/octet-stream",
		"dir.mp4/file":     "application/octet-stream",
		"x.mp4-":           "application/octet-stream",
		"x.":               "application/octet-stream",
		"x.tar.gz":         "application/gzip",
		"Some.Show/ep.wmv": "application/octet-stream",
	} {
		if got := ContentType(path); got != want {
			t.Errorf("ContentType(%q) = %q; want %q", path, got, want)
		}
	}
}

// --- fixtures ----------------------------------------------------------------

type fixture struct {
	root     string
	torrent  []byte
	infoHash string
	pieces   int
	data     map[string][]byte // keyed by torrent path ("<name>/<file>")
}

func makeFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	fx := fixture{root: root, data: map[string][]byte{}}
	rng := rand.New(rand.NewChaCha8([32]byte{4, 2}))
	for p, size := range map[string]int{moviePath: movieSize, subsPath: 1 << 10} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
		fx.data[p] = data
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(filepath.Join(root, movieName)); err != nil {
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

func newEngine(t *testing.T, dir string) *torrentengine.Engine {
	t.Helper()
	e, err := torrentengine.New(torrentengine.Config{
		DownloadsDir:     dir,
		PreloadTorrent:   2, // no preloading: tests have no peers
		PreloadFile:      2,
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
	return e
}

// seeder returns an engine torrent whose data is all on disk and verified.
func seeder(t *testing.T, fx fixture) *torrentengine.Torrent {
	t.Helper()
	bf := torrentengine.NewBitfield(fx.pieces)
	for i := range fx.pieces {
		bf.Set(i, true)
	}
	tor, err := newEngine(t, fx.root).Add(context.Background(), fx.torrent, bf)
	if err != nil {
		t.Fatal(err)
	}
	return tor
}

// leecher returns an engine and its torrent with no data and no peers: reads
// block until their context ends.
func leecher(t *testing.T, fx fixture) (*torrentengine.Engine, *torrentengine.Torrent) {
	t.Helper()
	e := newEngine(t, t.TempDir())
	tor, err := e.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e, tor
}

type getOrAddCall struct {
	userID             int64
	imdbID             string
	typ                media.Type
	sourceID, infoHash string
}

// fakeSource is a TorrentSource serving one engine torrent.
type fakeSource struct {
	mu        sync.Mutex
	tor       *torrentengine.Torrent
	err       error
	sizes     map[string]int64
	sizesErr  error
	calls     []getOrAddCall
	sizeCalls []string
	views     []string // "<userID>/<infoHash>"
	viewErr   error
	onView    func(ctx context.Context) error // when set, answers RecordView
}

func (f *fakeSource) RecordView(ctx context.Context, userID int64, infoHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onView != nil {
		return f.onView(ctx)
	}
	f.views = append(f.views, strconv.FormatInt(userID, 10)+"/"+infoHash)
	return f.viewErr
}

func (f *fakeSource) GetOrAdd(_ context.Context, userID int64, imdbID string, t media.Type, sourceID, infoHash string) (*torrentengine.Torrent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, getOrAddCall{userID, imdbID, t, sourceID, infoHash})
	return f.tor, f.err
}

func (f *fakeSource) FileSizes(_ context.Context, infoHash, sourceID string) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sizeCalls = append(f.sizeCalls, infoHash+"/"+sourceID)
	return f.sizes, f.sizesErr
}

func (f *fakeSource) getOrAddCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

var _ TorrentSource = (*torrentstore.Store)(nil)

type rig struct {
	db *sql.DB
	r  chi.Router
}

func newRig(t *testing.T, d *sql.DB, src TorrentSource, open func(context.Context, torrentengine.File) io.ReadSeekCloser) *rig {
	t.Helper()
	return newRigWith(t, d, src, open, nil)
}

// newRigWith is newRig with mod applied to the dependencies.
func newRigWith(t *testing.T, d *sql.DB, src TorrentSource, open func(context.Context, torrentengine.File) io.ReadSeekCloser, mod func(*PlayDeps)) *rig {
	t.Helper()
	if d == nil {
		d = dbtest.Fixture(t)
	}
	users := &user.Store{DB: d}
	deps := PlayDeps{
		Auth:     &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Config:   &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torrents: src,
	}
	if mod != nil {
		mod(&deps)
	}
	p := newPlayer(deps)
	if open != nil {
		p.open = open
	}
	g := &rig{db: d, r: chi.NewRouter()}
	g.r.Route("/api", p.routes)
	return g
}

func streamURL(token string, mod func(url.Values)) string {
	q := url.Values{}
	q.Set("type", "movie")
	q.Set("imdbId", "tt1234567")
	q.Set("torrentSourceId", sourceID)
	q.Set("infoHash", "ABCDEF1234567890abcdef1234567890abcdef12")
	q.Set("filePath", moviePath)
	if mod != nil {
		mod(q)
	}
	return "/api/auth/" + token + "/stream?" + q.Encode()
}

func (g *rig) do(method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	g.r.ServeHTTP(w, req)
	return w
}

// --- guards and validation ---------------------------------------------------

func TestPlayGuards(t *testing.T) {
	src := &fakeSource{err: errors.New("must not be called")}

	t.Run("unconfigured beats bad token", func(t *testing.T) {
		d := dbtest.Fixture(t)
		if _, err := d.Exec(`DELETE FROM configuration`); err != nil {
			t.Fatal(err)
		}
		g := newRig(t, d, src, nil)
		for _, m := range []string{"GET", "HEAD"} {
			w := g.do(m, streamURL("nope", nil), nil)
			if w.Code != 500 || (m == "GET" && w.Body.String() != "Addon configuration is missing.") {
				t.Fatalf("%s: got %d %q", m, w.Code, w.Body)
			}
		}
	})

	g := newRig(t, nil, src, nil)
	for _, m := range []string{"GET", "HEAD"} {
		if w := g.do(m, streamURL("nope", nil), nil); w.Code != 401 {
			t.Fatalf("%s bad token: got %d", m, w.Code)
		}
	}

	for name, tc := range map[string]struct {
		mod  func(url.Values)
		want string
	}{
		"bad type":        {func(q url.Values) { q.Set("type", "tv") }, "Invalid type"},
		"no type":         {func(q url.Values) { q.Del("type") }, "Invalid type"},
		"imdb no tt":      {func(q url.Values) { q.Set("imdbId", "1234567") }, "Invalid IMDb ID"},
		"imdb bad tail":   {func(q url.Values) { q.Set("imdbId", "tt12x") }, "Invalid IMDb ID"},
		"no imdb":         {func(q url.Values) { q.Del("imdbId") }, "Invalid IMDb ID"},
		"no source":       {func(q url.Values) { q.Del("torrentSourceId") }, "Invalid torrentSourceId"},
		"empty source":    {func(q url.Values) { q.Set("torrentSourceId", "") }, "Invalid torrentSourceId"},
		"no info hash":    {func(q url.Values) { q.Del("infoHash") }, "Invalid infoHash"},
		"no file path":    {func(q url.Values) { q.Del("filePath") }, "Invalid filePath"},
		"empty file path": {func(q url.Values) { q.Set("filePath", "") }, "Invalid filePath"},
	} {
		w := g.do("GET", streamURL(aliceToken, tc.mod), nil)
		if w.Code != 400 || w.Body.String() != tc.want {
			t.Errorf("%s: got %d %q; want 400 %q", name, w.Code, w.Body, tc.want)
		}
		if w := g.do("HEAD", streamURL(aliceToken, tc.mod), nil); w.Code != 400 {
			t.Errorf("%s HEAD: got %d", name, w.Code)
		}
	}
	if n := src.getOrAddCalls(); n != 0 {
		t.Fatalf("GetOrAdd called %d times", n)
	}
}

func TestPlayPassesQueryToSource(t *testing.T) {
	fx := makeFixture(t)
	src := &fakeSource{tor: seeder(t, fx)}
	g := newRig(t, nil, src, nil)
	w := g.do("GET", streamURL(aliceToken, func(q url.Values) {
		q.Set("type", "series")
		q.Set("imdbId", "tt7654321:1:2.json")
	}), map[string]string{"Range": "bytes=0-0"})
	if w.Code != 206 {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	want := getOrAddCall{aliceID, "tt7654321:1:2", media.Series, sourceID, "ABCDEF1234567890abcdef1234567890abcdef12"}
	if len(src.calls) != 1 || src.calls[0] != want {
		t.Fatalf("calls = %+v; want %+v", src.calls, want)
	}
}

// --- HEAD --------------------------------------------------------------------

func TestHead(t *testing.T) {
	src := &fakeSource{
		err:   errors.New("HEAD must not add"),
		sizes: map[string]int64{moviePath: 5_000_000_000, subsPath: 1024, movieName + "/empty.mp4": 0},
	}
	g := newRig(t, nil, src, nil)

	w := g.do("HEAD", streamURL(aliceToken, nil), nil)
	if w.Code != 200 || w.Header().Get("Content-Length") != "5000000000" ||
		w.Header().Get("Content-Type") != "application/octet-stream" || w.Body.Len() != 0 {
		t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	if len(src.sizeCalls) != 1 || src.sizeCalls[0] != "ABCDEF1234567890abcdef1234567890abcdef12/"+sourceID {
		t.Fatalf("FileSizes calls = %v", src.sizeCalls)
	}

	w = g.do("HEAD", streamURL(aliceToken, func(q url.Values) { q.Set("filePath", movieName+"/x.mp4") }), nil)
	if w.Code != 404 || w.Body.String() != `Could not find requested file "`+movieName+`/x.mp4" in torrent "unknown" (ABCDEF1234567890abcdef1234567890abcdef12)` {
		t.Fatalf("unknown file: got %d %q", w.Code, w.Body)
	}
	// Like TS's `if (!fileSize)`, an empty file is not found either.
	if w := g.do("HEAD", streamURL(aliceToken, func(q url.Values) { q.Set("filePath", movieName+"/empty.mp4") }), nil); w.Code != 404 {
		t.Fatalf("empty file: got %d", w.Code)
	}
	if n := src.getOrAddCalls(); n != 0 {
		t.Fatalf("HEAD called GetOrAdd %d times", n)
	}

	src.sizesErr = httpx.Errorf(502, "nCore down")
	if w := g.do("HEAD", streamURL(aliceToken, nil), nil); w.Code != 502 {
		t.Fatalf("sizes error: got %d", w.Code)
	}
}

// --- GET ---------------------------------------------------------------------

func TestGetStreamsRange(t *testing.T) {
	fx := makeFixture(t)
	src := &fakeSource{tor: seeder(t, fx)}
	g := newRig(t, nil, src, nil)
	data := fx.data[moviePath]
	size := strconv.Itoa(len(data))

	for _, tc := range []struct {
		name, rng  string
		start, end int
	}{
		{"explicit", "bytes=100-199", 100, 199},
		{"no header", "", 0, len(data) - 1},
		{"suffix", "bytes=-500", len(data) - 500, len(data) - 1},
		{"multi takes first", "bytes=40000-40009,0-9", 40000, 40009},
		{"across pieces", "bytes=16000-50000", 16000, 50000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.rng != "" {
				hdr["Range"] = tc.rng
			}
			w := g.do("GET", streamURL(aliceToken, nil), hdr)
			if w.Code != 206 {
				t.Fatalf("got %d %q", w.Code, w.Body)
			}
			h := w.Header()
			n := tc.end - tc.start + 1
			if h.Get("Content-Range") != "bytes "+strconv.Itoa(tc.start)+"-"+strconv.Itoa(tc.end)+"/"+size ||
				h.Get("Content-Length") != strconv.Itoa(n) ||
				h.Get("Content-Type") != "application/octet-stream" ||
				h.Get("Accept-Ranges") != "bytes" {
				t.Fatalf("headers = %v", h)
			}
			if !bytes.Equal(w.Body.Bytes(), data[tc.start:tc.end+1]) {
				t.Fatalf("body: got %d bytes, want %d matching bytes", w.Body.Len(), n)
			}
		})
	}

	t.Run("content type from path", func(t *testing.T) {
		w := g.do("GET", streamURL(aliceToken, func(q url.Values) { q.Set("filePath", subsPath) }), nil)
		if w.Code != 206 || w.Body.Len() != 1024 || w.Header().Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("got %d %v %d", w.Code, w.Header(), w.Body.Len())
		}
	})

	t.Run("unsatisfiable", func(t *testing.T) {
		w := g.do("GET", streamURL(aliceToken, nil), map[string]string{"Range": "bytes=5000000-"})
		if w.Code != 416 || w.Body.String() != "Unsatisfiable range header" || w.Header().Get("Content-Range") != "bytes */"+size {
			t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
		}
	})

	t.Run("malformed", func(t *testing.T) {
		w := g.do("GET", streamURL(aliceToken, nil), map[string]string{"Range": "bytes=abc"})
		if w.Code != 416 || w.Body.String() != "Malformed range header" || w.Header().Get("Content-Range") != "bytes */"+size {
			t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
		}
	})

	t.Run("file not found", func(t *testing.T) {
		w := g.do("GET", streamURL(aliceToken, func(q url.Values) { q.Set("filePath", "The.Movie.mkv") }), nil)
		want := `Could not find requested file "The.Movie.mkv" in torrent "` + movieName + `" (ABCDEF1234567890abcdef1234567890abcdef12)`
		if w.Code != 404 || w.Body.String() != want {
			t.Fatalf("got %d %q", w.Code, w.Body)
		}
	})

	t.Run("source error", func(t *testing.T) {
		g := newRig(t, nil, &fakeSource{err: httpx.Errorf(502, "nCore down")}, nil)
		if w := g.do("GET", streamURL(aliceToken, nil), nil); w.Code != 502 || w.Body.String() != "nCore down" {
			t.Fatalf("got %d %q", w.Code, w.Body)
		}
	})
}

// --- with the real torrent store ---------------------------------------------

type fakeNcore struct {
	torrent   []byte
	urls      atomic.Int32
	downloads atomic.Int32
	gate      chan struct{}
}

func (f *fakeNcore) TorrentURLByID(_ context.Context, id string) (string, error) {
	f.urls.Add(1)
	return "https://ncore.test/" + id, nil
}

func (f *fakeNcore) SeedRequiredInfoHashes(context.Context) ([]string, error) { return nil, nil }

func (f *fakeNcore) Download(ctx context.Context, _ string) ([]byte, *torrentfile.Details, error) {
	f.downloads.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	d, err := torrentfile.Parse(f.torrent)
	return f.torrent, d, err
}

type storeRig struct {
	*rig
	store *torrentstore.Store
	nc    *fakeNcore
	srv   *httptest.Server
	fx    fixture
}

func newStoreRig(t *testing.T) storeRig {
	t.Helper()
	fx := makeFixture(t)
	d := dbtest.Fixture(t)
	dir := t.TempDir()
	nc := &fakeNcore{torrent: fx.torrent}
	s := &torrentstore.Store{DB: d, Ncore: nc, DownloadsDir: dir, Engine: newEngine(t, dir)}
	g := newRig(t, d, s, nil)
	srv := httptest.NewServer(g.r)
	t.Cleanup(srv.Close)
	return storeRig{rig: g, store: s, nc: nc, srv: srv, fx: fx}
}

// getHeaders sends a GET and returns the response once its headers arrive.
// The store's torrent has no peers, so the body never comes: the request is
// cancelled when the test ends.
func (g storeRig) getHeaders(t *testing.T, target string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", g.srv.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func (g storeRig) count(t *testing.T, q string) int {
	t.Helper()
	var n int
	if err := g.db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestHeadDoesNotAddThenGetAddsOnce(t *testing.T) {
	g := newStoreRig(t)
	target := streamURL(aliceToken, func(q url.Values) { q.Set("infoHash", g.fx.infoHash) })

	w := g.do("HEAD", target, nil)
	if w.Code != 200 || w.Header().Get("Content-Length") != strconv.Itoa(movieSize) {
		t.Fatalf("HEAD: got %d %v", w.Code, w.Header())
	}
	if n := len(g.store.Engine.List()); n != 0 {
		t.Fatalf("HEAD added %d torrents", n)
	}
	if n := g.count(t, `SELECT count(*) FROM torrents`); n != 0 {
		t.Fatalf("HEAD stored %d torrents", n)
	}

	res := g.getHeaders(t, target)
	if res.StatusCode != 206 || res.Header.Get("Content-Range") != "bytes 0-"+strconv.Itoa(movieSize-1)+"/"+strconv.Itoa(movieSize) {
		t.Fatalf("GET: got %d %v", res.StatusCode, res.Header)
	}
	if n := len(g.store.Engine.List()); n != 1 {
		t.Fatalf("GET added %d torrents", n)
	}
	if n := g.count(t, `SELECT count(*) FROM torrents`); n != 1 {
		t.Fatalf("GET stored %d torrents", n)
	}
}

func TestConcurrentGetsAddOnce(t *testing.T) {
	g := newStoreRig(t)
	g.nc.gate = make(chan struct{})
	target := streamURL(aliceToken, func(q url.Values) { q.Set("infoHash", g.fx.infoHash) })

	const n = 4
	codes := make(chan int, n)
	for range n {
		go func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", g.srv.URL+target, nil)
			req.Header.Set("Range", "bytes=0-99")
			res, err := g.srv.Client().Do(req)
			if err != nil {
				codes <- -1
				return
			}
			res.Body.Close()
			codes <- res.StatusCode
		}()
	}
	// Let every request reach the store before the download finishes.
	time.Sleep(200 * time.Millisecond)
	close(g.nc.gate)
	for range n {
		if c := <-codes; c != 206 {
			t.Fatalf("status %d", c)
		}
	}
	if u, d := g.nc.urls.Load(), g.nc.downloads.Load(); u != 1 || d != 1 {
		t.Fatalf("nCore URL lookups %d, downloads %d; want 1, 1", u, d)
	}
	if c := g.count(t, `SELECT count(*) FROM torrents`); c != 1 {
		t.Fatalf("stored %d torrents", c)
	}
	if c := len(g.store.Engine.List()); c != 1 {
		t.Fatalf("engine has %d torrents", c)
	}
}

// --- disconnect --------------------------------------------------------------

type closeRecorder struct {
	io.ReadSeekCloser
	closed chan struct{}
	once   sync.Once
}

func (c *closeRecorder) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.ReadSeekCloser.Close()
}

func TestClientDisconnectClosesReader(t *testing.T) {
	fx := makeFixture(t)
	e, tor := leecher(t, fx)
	var (
		mu      sync.Mutex
		readers []*closeRecorder
	)
	open := func(ctx context.Context, f torrentengine.File) io.ReadSeekCloser {
		r := &closeRecorder{ReadSeekCloser: f.NewReader(ctx), closed: make(chan struct{})}
		mu.Lock()
		readers = append(readers, r)
		mu.Unlock()
		return r
	}
	g := newRig(t, nil, &fakeSource{tor: tor}, open)
	srv := httptest.NewServer(g.r)
	defer srv.Close()
	client := srv.Client()

	request := func() {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+streamURL(aliceToken, nil), nil)
		req.Header.Set("Range", "bytes=1000-")
		res, err := client.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if res.StatusCode != 206 {
			cancel()
			t.Fatalf("status %d", res.StatusCode)
		}
		cancel() // disconnect mid-body
		_ = res.Body.Close()
		mu.Lock()
		r := readers[len(readers)-1]
		mu.Unlock()
		select {
		case <-r.closed:
		case <-time.After(time.Second):
			t.Fatal("reader not closed after disconnect")
		}
		client.CloseIdleConnections()
	}

	request() // warm up: the engine's per-torrent goroutines start on first read
	settle := func() int {
		time.Sleep(50 * time.Millisecond)
		return runtime.NumGoroutine()
	}
	base := settle()
	request()

	deadline := time.Now().Add(time.Second)
	var n int
	for {
		n = runtime.NumGoroutine()
		if n-base <= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n-base > 2 {
		buf := make([]byte, 1<<20)
		t.Fatalf("goroutines: %d before, %d after\n%s", base, n, buf[:runtime.Stack(buf, true)])
	}
	if _, ok := e.Get(tor.InfoHash()); !ok {
		t.Fatal("torrent dropped after disconnect; it must keep seeding")
	}
}

// --- shutdown ------------------------------------------------------------------

// Shutdown cancels Stopping first: an in-flight stream waiting for peers ends
// at once instead of holding http.Server.Shutdown for the whole budget.
func TestStoppingEndsInFlightStream(t *testing.T) {
	fx := makeFixture(t)
	_, tor := leecher(t, fx)
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	closed := make(chan struct{})
	open := func(ctx context.Context, f torrentengine.File) io.ReadSeekCloser {
		return &closeRecorder{ReadSeekCloser: f.NewReader(ctx), closed: closed}
	}
	g := newRigWith(t, nil, &fakeSource{tor: tor}, open, func(d *PlayDeps) { d.Stopping = stopping })
	srv := httptest.NewServer(g.r)
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL+streamURL(aliceToken, nil), nil)
	req.Header.Set("Range", "bytes=1000-")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 206 {
		t.Fatalf("status %d", res.StatusCode)
	}

	bodyDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, res.Body)
		bodyDone <- err
	}()
	select {
	case err := <-bodyDone:
		t.Fatalf("stream ended before Stopping: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	stop()
	select {
	case <-bodyDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stream still running after Stopping was canceled")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("reader not closed")
	}
}

// blockingSource's GetOrAdd waits for its context, like an add waiting for
// nCore or for metadata.
type blockingSource struct{ fakeSource }

func (b *blockingSource) GetOrAdd(ctx context.Context, _ int64, _ string, _ media.Type, _, _ string) (*torrentengine.Torrent, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestStoppingEndsPendingAdd(t *testing.T) {
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	g := newRigWith(t, nil, &blockingSource{}, nil, func(d *PlayDeps) { d.Stopping = stopping })
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.do("GET", streamURL(aliceToken, nil), nil)
	}()
	select {
	case <-done:
		t.Fatal("request ended before Stopping")
	case <-time.After(100 * time.Millisecond):
	}
	stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("request still waiting for the add after Stopping was canceled")
	}
}

// A Range position past int64 must be a 416 and must not reach the engine:
// a negative Seek used to panic inside anacrolix while holding its lock and
// hang every later request.
func TestHugeRangeDoesNotWedgeEngine(t *testing.T) {
	fx := makeFixture(t)
	g := newRig(t, nil, &fakeSource{tor: seeder(t, fx)}, nil)
	srv := httptest.NewServer(g.r)
	defer srv.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	size := strconv.Itoa(movieSize)

	get := func(rng string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+streamURL(aliceToken, nil), nil)
		req.Header.Set("Range", rng)
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", rng, err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("%s: %v", rng, err)
		}
		return res, b
	}

	for _, rng := range []string{
		"bytes=9223372036854775808-",
		"bytes=10000000000000000000-",
		"bytes=18446744073709551617-18446744073709551617",
		"bytes=9223372036854775807-",
	} {
		res, b := get(rng)
		if res.StatusCode != 416 || string(b) != "Unsatisfiable range header" || res.Header.Get("Content-Range") != "bytes */"+size {
			t.Fatalf("%s: got %d %v %q", rng, res.StatusCode, res.Header, b)
		}
	}
	for rng, want := range map[string]string{
		"bytes=0-9223372036854775808": "bytes 0-" + strconv.Itoa(movieSize-1) + "/" + size,
		"bytes=-18446744073709551617": "bytes 0-" + strconv.Itoa(movieSize-1) + "/" + size,
	} {
		if res, b := get(rng); res.StatusCode != 206 || res.Header.Get("Content-Range") != want || len(b) != movieSize {
			t.Fatalf("%s: got %d %v %d bytes", rng, res.StatusCode, res.Header, len(b))
		}
	}

	res, b := get("bytes=100-199")
	if res.StatusCode != 206 || !bytes.Equal(b, fx.data[moviePath][100:200]) {
		t.Fatalf("follow-up: got %d, %d bytes", res.StatusCode, len(b))
	}
}
