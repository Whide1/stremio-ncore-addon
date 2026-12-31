package ncore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/fetch"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
)

const (
	testUser = "test-user"
	testPass = "validPass"
	passVal  = "pass-cookie-secret-0123456789"
	day      = 24 * time.Hour
)

// fakeNcore plays nCore: login.php, torrents.php (search JSON, details,
// download, plain page) and hitnrun.php. Every request is counted by
// path + raw query.
type fakeNcore struct {
	t   *testing.T
	srv *httptest.Server

	mu   sync.Mutex
	hits map[string]int
	reqs []*http.Request

	login       http.HandlerFunc
	search      func(w http.ResponseWriter, r *http.Request, page int)
	details     map[string]string // nCore ID → HTML
	files       map[string][]byte // nCore ID → .torrent bytes; missing → 500
	hitnrun     string            // hitnrun.php, both views; what must be seeded when hitnrunAll is set
	hitnrunAll  string            // its showall=true view, when it differs
	hitnrunCode int               // status for hitnrun.php; 0 means 200
	pageCode    int               // status for plain GET /torrents.php
}

func newFake(t *testing.T) *fakeNcore {
	t.Helper()
	f := &fakeNcore{
		t:        t,
		hits:     map[string]int{},
		details:  map[string]string{},
		files:    map[string][]byte{},
		pageCode: http.StatusOK,
	}
	f.login = loginOK(time.Now().Add(30 * day))
	f.search = func(w http.ResponseWriter, r *http.Request, page int) { io.WriteString(w, "<html>No results</html>") }
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeNcore) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.Path+"?"+r.URL.RawQuery]++
	f.reqs = append(f.reqs, r)
	login, search, hitnrun, pageCode, hitnrunCode := f.login, f.search, f.hitnrun, f.pageCode, f.hitnrunCode
	if r.URL.Query().Get("showall") == "true" && f.hitnrunAll != "" {
		hitnrun = f.hitnrunAll
	}
	q := r.URL.Query()
	html, okDetails := f.details[q.Get("id")]
	file, okFile := f.files[q.Get("id")]
	f.mu.Unlock()
	switch {
	case r.URL.Path == "/login.php":
		login(w, r)
	case r.URL.Path == "/hitnrun.php":
		if hitnrunCode != 0 {
			w.WriteHeader(hitnrunCode)
		}
		io.WriteString(w, hitnrun)
	case r.URL.Path == "/torrents.php" && q.Get("action") == "details":
		if !okDetails {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, html)
	case r.URL.Path == "/torrents.php" && q.Get("action") == "download":
		if !okFile {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Write(file)
	case r.URL.Path == "/torrents.php" && q.Get("jsons") == "true":
		page, _ := strconv.Atoi(q.Get("oldal"))
		search(w, r, page)
	case r.URL.Path == "/torrents.php":
		w.WriteHeader(pageCode)
	default:
		http.NotFound(w, r)
	}
}

// set changes the fake's behaviour after requests have been served.
func (f *fakeNcore) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeNcore) count(pathAndQuery string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[pathAndQuery]
}

func (f *fakeNcore) countPrefix(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for k, v := range f.hits {
		if strings.HasPrefix(k, prefix) {
			n += v
		}
	}
	return n
}

func (f *fakeNcore) client() *Client {
	c := New(f.srv.URL, testUser, testPass)
	// No batching: keeps the tests fast.
	c.Torrents = &fetch.TorrentFetcher{Client: &http.Client{}, Timeout: 5 * time.Second}
	return c
}

// result returns a search result whose torrent is served from file name.
func (f *fakeNcore) result(id, file string) SearchResult {
	f.t.Helper()
	b, err := os.ReadFile("../torrentfile/testdata/" + file)
	if err != nil {
		f.t.Fatal(err)
	}
	f.files[id] = b
	return f.resultNoFile(id)
}

func (f *fakeNcore) resultNoFile(id string) SearchResult {
	return SearchResult{
		TorrentID:   id,
		Category:    "hd_hun",
		ReleaseName: "Release." + id,
		DetailsURL:  f.srv.URL + "/torrents.php?action=details&id=" + id,
		DownloadURL: f.srv.URL + "/torrents.php?action=download&id=" + id + "&key=secretkey" + id,
		IMDBID:      "tt1375666",
		Size:        "1000",
		Type:        "movie",
		Seeders:     "5",
		Leechers:    "1",
	}
}

func jsonPage(t *testing.T, total int, results []SearchResult) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"results":       results,
		"total_results": strconv.Itoa(total),
		"onpage":        len(results),
		"perpage":       "25",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func loginOK(expires time.Time) http.HandlerFunc {
	exp := expires.UTC().Format(http.TimeFormat)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "index.php")
		w.Header().Add("Set-Cookie", "nick="+testUser+"; expires="+exp+"; Max-Age=2592000; path=/; secure; HttpOnly")
		w.Header().Add("Set-Cookie", "pass="+passVal+"; expires="+exp+"; Max-Age=2592000; path=/; secure; HttpOnly")
		w.Header().Add("Set-Cookie", "nyelv=hu; expires="+exp+"; Max-Age=2592000; path=/")
		w.WriteHeader(http.StatusFound)
	}
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func infoHashOf(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile("../torrentfile/testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return d.InfoHash
}

// captureLogs sends slog output to a buffer for the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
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

func ids(ts []*Torrent) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.SourceID
	}
	return out
}

// --- Cookies -------------------------------------------------------------

func TestCookiesSuccessfulLogin(t *testing.T) {
	f := newFake(t)
	var form map[string][]string
	var method, contentType string
	ok := f.login
	f.login = func(w http.ResponseWriter, r *http.Request) {
		method, contentType = r.Method, r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
		} else {
			form = r.MultipartForm.Value
		}
		ok(w, r)
	}
	c := f.client()

	got, err := c.Cookies(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := "nick=test-user; pass=" + passVal + "; nyelv=hu"; got != want {
		t.Fatalf("cookies = %q, want %q", got, want)
	}
	if method != http.MethodPost || !strings.HasPrefix(contentType, "multipart/form-data") {
		t.Fatalf("login request = %s %s", method, contentType)
	}
	want := map[string]string{"set_lang": "hu", "submitted": "1", "nev": testUser, "pass": testPass, "ne_leptessen_ki": "1"}
	for k, v := range want {
		if len(form[k]) != 1 || form[k][0] != v {
			t.Errorf("form[%s] = %v, want %q", k, form[k], v)
		}
	}
	if len(form) != len(want) {
		t.Errorf("form = %v", form)
	}

	// Cached: no second login.
	if again, err := c.Cookies(context.Background()); err != nil || again != got {
		t.Fatalf("second call = %q, %v", again, err)
	}
	if n := f.count("/login.php?"); n != 1 {
		t.Fatalf("logins = %d, want 1", n)
	}
}

func TestCookiesRefetchedWhenExpired(t *testing.T) {
	f := newFake(t)
	expires := time.Now().Add(30 * day).Truncate(time.Second)
	f.login = loginOK(expires)
	c := f.client()
	now := time.Now()
	c.Now = func() time.Time { return now }

	if _, err := c.Cookies(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = expires.Add(-2 * time.Second) // still more than 1 s away
	if _, err := c.Cookies(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count("/login.php?"); n != 1 {
		t.Fatalf("logins = %d, want 1", n)
	}
	now = expires.Add(-time.Second) // not more than 1 s away
	if _, err := c.Cookies(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count("/login.php?"); n != 2 {
		t.Fatalf("logins = %d, want 2", n)
	}
	now = expires.Add(day)
	f.set(func() { f.login = loginOK(now.Add(30 * day)) })
	if _, err := c.Cookies(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count("/login.php?"); n != 3 {
		t.Fatalf("logins = %d, want 3", n)
	}
}

func TestCookiesWithoutExpiresNotCached(t *testing.T) {
	f := newFake(t)
	f.login = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "pass="+passVal+"; path=/")
		w.WriteHeader(http.StatusFound)
	}
	c := f.client()
	for i := 0; i < 2; i++ {
		got, err := c.Cookies(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got != "pass="+passVal {
			t.Fatalf("cookies = %q", got)
		}
	}
	if n := f.count("/login.php?"); n != 2 {
		t.Fatalf("logins = %d, want 2", n)
	}
}

func assertLoginFailure(t *testing.T, err error) {
	t.Helper()
	var he *httpx.Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v (%T), want *httpx.Error", err, err)
	}
	if he.Status != http.StatusInternalServerError || he.Message != "Failed to get cookies from nCore" {
		t.Fatalf("err = %d %q", he.Status, he.Message)
	}
	if err.Error() != "Failed to get cookies from nCore" {
		t.Fatalf("err.Error() = %q", err.Error())
	}
}

func TestCookiesWrongCredentialsMessage(t *testing.T) {
	logs := captureLogs(t)
	f := newFake(t)
	f.login = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "login.php?problema=1&set_lang=hu")
		w.Header().Add("Set-Cookie", "nick=deleted; expires=Thu, 01-Jan-1970 00:00:01 GMT; Max-Age=0; path=/")
		w.Header().Add("Set-Cookie", "pass=deleted; expires=Thu, 01-Jan-1970 00:00:01 GMT; Max-Age=0; path=/")
		w.Header().Add("Set-Cookie", "PHPSESSID=session-secret-value; path=/")
		w.WriteHeader(http.StatusFound)
		io.WriteString(w, "Invalid credentials")
	}
	c := New(f.srv.URL, testUser, "invalidPass-secret")

	_, err := c.Cookies(context.Background())
	assertLoginFailure(t, err)
	var le *LoginError
	if !errors.As(err, &le) {
		t.Fatalf("cause = %v, want *LoginError", err)
	}
	full := fmt.Sprintf("%v %+v %#v", err, err, le) + errors.Unwrap(err).Error() + logs.String()
	for _, secret := range []string{"invalidPass-secret", "session-secret-value"} {
		if strings.Contains(full, secret) {
			t.Fatalf("%q leaked into error or logs: %s", secret, full)
		}
	}
}

func TestCookiesNoSetCookie(t *testing.T) {
	f := newFake(t)
	f.login = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	_, err := f.client().Cookies(context.Background())
	assertLoginFailure(t, err)
	var le *LoginError
	if !errors.As(err, &le) {
		t.Fatalf("cause = %v, want *LoginError", err)
	}
}

func TestCookiesNetworkError(t *testing.T) {
	f := newFake(t)
	c := f.client()
	f.srv.Close()
	_, err := c.Cookies(context.Background())
	assertLoginFailure(t, err)
}

func TestCookiesSuccessDoesNotLogSecrets(t *testing.T) {
	logs := captureLogs(t)
	f := newFake(t)
	if _, err := f.client().Cookies(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := logs.String(); strings.Contains(s, passVal) || strings.Contains(s, testPass) {
		t.Fatalf("secret in logs: %s", s)
	}
}

// --- allPages / parsePage (ncore.utils.test.ts) ---------------------------

func TestAllPagesCombinesAvailablePages(t *testing.T) {
	first := []SearchResult{{TorrentID: "first"}}
	var called []int
	var mu sync.Mutex
	got, err := allPages(context.Background(), func(_ context.Context, p int) (searchPage, error) {
		mu.Lock()
		called = append(called, p)
		mu.Unlock()
		if p == 1 {
			return searchPage{Results: first, Total: 2}, nil
		}
		return searchPage{Total: 4}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TorrentID != "first" {
		t.Fatalf("got %+v", got)
	}
	if len(called) == 0 || called[0] != 1 {
		t.Fatalf("called = %v", called)
	}
}

func TestAllPagesKeepsSuccessfulPagesWhenOneFails(t *testing.T) {
	logs := captureLogs(t)
	first := []SearchResult{{TorrentID: "first", Category: "hd", ReleaseName: "First", Seeders: "1"}}
	called := map[int]bool{}
	var mu sync.Mutex
	got, err := allPages(context.Background(), func(_ context.Context, p int) (searchPage, error) {
		mu.Lock()
		called[p] = true
		mu.Unlock()
		switch p {
		case 1:
			return searchPage{Results: first, Total: 4}, nil
		case 2:
			return searchPage{Total: 4}, nil
		}
		return searchPage{}, errors.New("page unavailable")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != first[0] {
		t.Fatalf("got %+v", got)
	}
	if !called[2] || !called[3] || called[5] {
		t.Fatalf("called = %v", called)
	}
	if !strings.Contains(logs.String(), "page unavailable") {
		t.Fatalf("failed page not logged: %s", logs.String())
	}
}

func TestAllPagesFirstPageErrorReturned(t *testing.T) {
	_, err := allPages(context.Background(), func(context.Context, int) (searchPage, error) {
		return searchPage{}, errors.New("down")
	})
	if err == nil {
		t.Fatal("want error")
	}
}

func TestAllPagesEmptyFirstPageStops(t *testing.T) {
	n := 0
	got, err := allPages(context.Background(), func(context.Context, int) (searchPage, error) {
		n++
		return searchPage{Total: 50}, nil
	})
	if err != nil || len(got) != 0 || n != 1 {
		t.Fatalf("got %v, %v after %d calls", got, err, n)
	}
}

func TestParsePageJSON(t *testing.T) {
	p, ok := parsePage([]byte(`{"results":[{"torrent_id":"1","seeders":"3"}],"total_results":"7","onpage":1,"perpage":"25"}`))
	if !ok || p.Total != 7 || len(p.Results) != 1 || p.Results[0].TorrentID != "1" || p.Results[0].Seeders != "3" {
		t.Fatalf("got %+v, %v", p, ok)
	}
	p, ok = parsePage([]byte(`{"results":[],"total_results":"0","onpage":0,"perpage":"2"}`))
	if !ok || p.Total != 0 || len(p.Results) != 0 {
		t.Fatalf("got %+v, %v", p, ok)
	}
}

func TestParsePageHTMLIsEmpty(t *testing.T) {
	for _, body := range []string{"<html>No results</html>", "", "null", `{"foo":1}`, `[1,2]`} {
		p, ok := parsePage([]byte(body))
		if ok || len(p.Results) != 0 || p.Total != 0 {
			t.Fatalf("%q: got %+v, %v", body, p, ok)
		}
	}
}

// --- Search ---------------------------------------------------------------

func TestSearchByIMDbQuery(t *testing.T) {
	f := newFake(t)
	files := []string{"mentalist.torrent", "one-battle.torrent"}
	var results []SearchResult
	for i := 0; i < 8; i++ {
		results = append(results, f.result(strconv.Itoa(1000+i), files[i%2]))
	}
	var query, cookie string
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		query, cookie = r.URL.RawQuery, r.Header.Get("Cookie")
		io.WriteString(w, jsonPage(t, 8, results))
	}
	c := f.client()

	got, err := c.SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	if err != nil {
		t.Fatal(err)
	}
	wantQuery := "mire=tt1375666&miben=imdb&miszerint=seeders&kivalasztott_tipus=xvid_hun%2Cxvid%2Cdvd_hun%2Cdvd%2Cdvd9_hun%2Cdvd9%2Chd_hun%2Chd&tipus=kivalasztottak_kozott&jsons=true&oldal=1"
	if query != wantQuery {
		t.Fatalf("query = %s\nwant    %s", query, wantQuery)
	}
	if cookie != "nick=test-user; pass="+passVal+"; nyelv=hu" {
		t.Fatalf("cookie = %q", cookie)
	}
	if f.countPrefix("/torrents.php?mire=") != 1 {
		t.Fatal("want exactly one page request")
	}
	if len(got) != 8 {
		t.Fatalf("got %d torrents", len(got))
	}
	for i, tr := range got {
		want := NewTorrent(results[i], mustParse(t, files[i%2]))
		if tr.SourceID != want.SourceID || tr.InfoHash != want.InfoHash || tr.ReleaseName != want.ReleaseName ||
			tr.Name != want.Name || len(tr.Files) != len(want.Files) || tr.Seeders != 5 || tr.Category != "hd_hun" {
			t.Fatalf("torrent %d = %+v, want %+v", i, tr, want)
		}
	}
}

func mustParse(t *testing.T, file string) *torrentfile.Details {
	t.Helper()
	b, err := os.ReadFile("../torrentfile/testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSearchByTitleSeriesQuery(t *testing.T) {
	f := newFake(t)
	var query string
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		query = r.URL.RawQuery
		io.WriteString(w, jsonPage(t, 0, nil))
	}
	got, err := f.client().SearchByTitle(context.Background(), "The Office/US", media.Series, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	want := "mire=The+Office%2FUS&miben=name&miszerint=seeders&kivalasztott_tipus=xvidser_hun%2Cxvidser%2Cdvdser_hun%2Cdvdser%2Chdser_hun%2Chdser&tipus=kivalasztottak_kozott&jsons=true&oldal=1"
	if query != want {
		t.Fatalf("query = %s\nwant    %s", query, want)
	}
}

func TestSearchSpeculated(t *testing.T) {
	f := newFake(t)
	results := []SearchResult{f.result("1", "mentalist.torrent"), f.result("2", "one-battle.torrent")}
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, 2, results))
	}
	c := f.client()
	byIMDb, err := c.SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	if err != nil || len(byIMDb) != 2 {
		t.Fatalf("got %v, %v", byIMDb, err)
	}
	for _, tr := range byIMDb {
		if tr.IsSpeculated {
			t.Errorf("IMDb result %s is speculated", tr.SourceID)
		}
	}
	byTitle, err := c.SearchByTitle(context.Background(), "Inception", media.Movie, "", "")
	if err != nil || len(byTitle) != 2 {
		t.Fatalf("got %v, %v", byTitle, err)
	}
	for _, tr := range byTitle {
		if !tr.IsSpeculated {
			t.Errorf("title result %s is not speculated", tr.SourceID)
		}
	}
}

func TestSearchRequestFailsIsEmpty(t *testing.T) {
	f := newFake(t)
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
	got, err := f.client().SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestSearchHTMLBodyIsEmpty(t *testing.T) {
	f := newFake(t)
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, readFixture(t, "not-found.html"))
	}
	got, err := f.client().SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestSearchLoginFailureIsError(t *testing.T) {
	f := newFake(t)
	f.login = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	_, err := f.client().SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	assertLoginFailure(t, err)
}

func TestSearchSkipsFailedDownload(t *testing.T) {
	logs := captureLogs(t)
	f := newFake(t)
	results := []SearchResult{
		f.result("1", "mentalist.torrent"),
		f.resultNoFile("2"), // download answers 500
		f.result("3", "one-battle.torrent"),
	}
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, 3, results))
	}
	got, err := f.client().SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if g := ids(got); len(g) != 2 || g[0] != "1" || g[1] != "3" {
		t.Fatalf("ids = %v, want [1 3]", g)
	}
	if got[0].InfoHash != infoHashOf(t, "mentalist.torrent") || got[1].InfoHash != infoHashOf(t, "one-battle.torrent") {
		t.Fatal("info hashes do not match their results")
	}
	if n := f.countPrefix("/torrents.php?action=download&id=2&"); n != 1 {
		t.Fatalf("failed download requested %d times", n)
	}
	s := logs.String()
	if !strings.Contains(s, "status 500") {
		t.Fatalf("failed download not logged: %s", s)
	}
	if strings.Contains(s, "secretkey") {
		t.Fatalf("download key leaked into logs: %s", s)
	}
}

func TestSearchPagesConcurrently(t *testing.T) {
	f := newFake(t)
	var all []SearchResult
	for i := 0; i < 75; i++ {
		all = append(all, f.result(fmt.Sprintf("%03d", i), "mentalist.torrent"))
	}
	page3 := make(chan struct{})
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		switch page {
		case 2: // only answers once page 3 has been requested too
			select {
			case <-page3:
			case <-time.After(5 * time.Second):
				t.Error("page 3 not requested while page 2 was pending")
			}
		case 3:
			close(page3)
		}
		if page < 1 || page > 3 {
			t.Errorf("unexpected page %d", page)
			io.WriteString(w, jsonPage(t, 75, nil))
			return
		}
		io.WriteString(w, jsonPage(t, 75, all[(page-1)*25:page*25]))
	}
	got, err := f.client().SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 75 {
		t.Fatalf("got %d torrents, want 75", len(got))
	}
	for i, tr := range got {
		if tr.SourceID != all[i].TorrentID {
			t.Fatalf("torrent %d = %s, want %s", i, tr.SourceID, all[i].TorrentID)
		}
	}
	if n := f.countPrefix("/torrents.php?mire="); n != 3 {
		t.Fatalf("page requests = %d, want 3", n)
	}
}

func TestSearchHTMLPageNotCached(t *testing.T) {
	f := newFake(t)
	c := f.client()
	for i := 0; i < 2; i++ {
		if got, err := c.SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", ""); err != nil || len(got) != 0 {
			t.Fatalf("got %v, %v", got, err)
		}
	}
	if n := f.countPrefix("/torrents.php?mire="); n != 2 {
		t.Fatalf("page requests = %d, want 2 (HTML must not be cached)", n)
	}
}

func TestSearchJSONPageCached(t *testing.T) {
	f := newFake(t)
	results := []SearchResult{f.result("1", "mentalist.torrent")}
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, 1, results))
	}
	c := f.client()
	for i := 0; i < 2; i++ {
		if got, err := c.SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", ""); err != nil || len(got) != 1 {
			t.Fatalf("got %v, %v", got, err)
		}
	}
	if n := f.countPrefix("/torrents.php?mire="); n != 1 {
		t.Fatalf("page requests = %d, want 1 (JSON must be cached)", n)
	}
}

// --- Details --------------------------------------------------------------

func TestTorrentURLByID(t *testing.T) {
	f := newFake(t)
	f.details["3037290"] = readFixture(t, "torrent-details.html")
	c := f.client()
	got, err := c.TorrentURLByID(context.Background(), "3037290")
	if err != nil {
		t.Fatal(err)
	}
	if want := f.srv.URL + "/torrents.php?action=download&id=3037290&key=mockkey"; got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}
	f.mu.Lock()
	last := f.reqs[len(f.reqs)-1]
	f.mu.Unlock()
	if last.URL.RawQuery != "action=details&id=3037290" || last.Header.Get("Cookie") == "" {
		t.Fatalf("details request = %s cookie=%q", last.URL, last.Header.Get("Cookie"))
	}
	// A valid details page is cached.
	if _, err := c.TorrentURLByID(context.Background(), "3037290"); err != nil {
		t.Fatal(err)
	}
	if n := f.count("/torrents.php?action=details&id=3037290"); n != 1 {
		t.Fatalf("details requests = %d, want 1", n)
	}
}

func TestTorrentURLByIDNotFound(t *testing.T) {
	f := newFake(t)
	f.details["123456"] = readFixture(t, "not-found.html")
	c := f.client()
	for i := 0; i < 2; i++ {
		_, err := c.TorrentURLByID(context.Background(), "123456")
		var nf *TorrentNotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("err = %v (%T), want *TorrentNotFoundError", err, err)
		}
		if err.Error() != "Torrent with nCore ID 123456 not found" {
			t.Fatalf("message = %q", err.Error())
		}
	}
	if n := f.count("/torrents.php?action=details&id=123456"); n != 1 {
		t.Fatalf("details requests = %d, want 1 (not-found page is cached)", n)
	}
}

func TestTorrentURLByIDNoLinkNotCached(t *testing.T) {
	f := newFake(t)
	f.details["42"] = "<html><body>Please log in</body></html>"
	c := f.client()
	for i := 0; i < 2; i++ {
		_, err := c.TorrentURLByID(context.Background(), "42")
		var he *httpx.Error
		if !errors.As(err, &he) || he.Status != 500 || he.Message != `Failed to get torrent URL from nCore for nCore ID "42"` {
			t.Fatalf("err = %v", err)
		}
		var nf *TorrentNotFoundError
		if errors.As(err, &nf) {
			t.Fatal("not a not-found page")
		}
	}
	if n := f.count("/torrents.php?action=details&id=42"); n != 2 {
		t.Fatalf("details requests = %d, want 2 (logged-out page must not be cached)", n)
	}
}

func TestTorrentURLByIDBadStatus(t *testing.T) {
	f := newFake(t)
	_, err := f.client().TorrentURLByID(context.Background(), "7") // 404
	var he *httpx.Error
	if !errors.As(err, &he) || he.Message != `Failed to get torrent URL from nCore for nCore ID "7"` {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(fmt.Sprint(he.Cause), "status 404") {
		t.Fatalf("cause = %v", he.Cause)
	}
}

// --- Hit and run ----------------------------------------------------------

func TestSeedRequiredIDs(t *testing.T) {
	f := newFake(t)
	f.hitnrun = readFixture(t, "hitnrun.html")
	got, err := f.client().SeedRequiredIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "4054824" {
		t.Fatalf("ids = %v, want [4054824]", got)
	}
	if n := f.countPrefix("/hitnrun.php"); n != 1 || f.count("/hitnrun.php?showall=false") != 1 {
		t.Fatalf("hitnrun requests = %d", n)
	}
	f.mu.Lock()
	last := f.reqs[len(f.reqs)-1]
	f.mu.Unlock()
	if last.Header.Get("Cookie") == "" {
		t.Fatal("no cookie on hitnrun request")
	}
}

// hnrPage wraps rows in a page with nCore's real hit-and-run title.
func hnrPage(rows ...string) string {
	return "<html><head><title>nCore | Seed kötelezett torrentek</title></head><body>" + strings.Join(rows, "") + "</body></html>"
}

const hnrRow = `<div class="%s"><div class="hnr_tname"><a href="torrents.php?action=details&amp;id=%s">x</a></div><div class="hnr_ttimespent"><span>%s</span></div></div>`

func TestSeedRequiredInfoHashesSkipsRemoved(t *testing.T) {
	logs := captureLogs(t)
	f := newFake(t)
	f.hitnrun = hnrPage(
		fmt.Sprintf(hnrRow, "hnr_all", "123456", "1ó 2p"),
		fmt.Sprintf(hnrRow, "hnr_all2", "999", "-"),
		fmt.Sprintf(hnrRow, "hnr_all2", "3037290", "26ó 15p"),
	)
	f.details["123456"] = readFixture(t, "not-found.html")
	f.details["3037290"] = readFixture(t, "torrent-details.html")
	f.result("3037290", "mentalist.torrent")

	got, err := f.client().SeedRequiredInfoHashes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := infoHashOf(t, "mentalist.torrent"); len(got) != 1 || got[0] != want {
		t.Fatalf("hashes = %v, want [%s]", got, want)
	}
	if n := f.countPrefix("/torrents.php?action=details"); n != 2 {
		t.Fatalf("details requests = %d, want 2", n)
	}
	if n := f.countPrefix("/torrents.php?action=download"); n != 1 {
		t.Fatalf("downloads = %d, want 1", n)
	}
	if !strings.Contains(logs.String(), "123456") || strings.Contains(logs.String(), "mockkey") {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestInfoHashByID(t *testing.T) {
	f := newFake(t)
	f.details["3037290"] = readFixture(t, "torrent-details.html")
	f.details["123456"] = readFixture(t, "not-found.html")
	f.result("3037290", "mentalist.torrent")
	got, err := f.client().InfoHashByID(context.Background(), "3037290")
	if want := infoHashOf(t, "mentalist.torrent"); err != nil || got != want {
		t.Fatalf("got %q, %v, want %q", got, err, want)
	}
	_, err = f.client().InfoHashByID(context.Background(), "123456")
	var nf *TorrentNotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want not found", err)
	}
}

// The cleanup looks the same ids up after every restart.
func TestInfoHashByIDUsesTheStoredDetails(t *testing.T) {
	f := newFake(t)
	f.details["3037290"] = readFixture(t, "torrent-details.html")
	f.result("3037290", "mentalist.torrent")
	dir, want := t.TempDir(), infoHashOf(t, "mentalist.torrent")
	for i := range 2 {
		c := f.client()
		c.UseDetailsDir(dir)
		if got, err := c.InfoHashByID(context.Background(), "3037290"); err != nil || got != want {
			t.Fatalf("lookup %d: got %q, %v, want %q", i, got, err, want)
		}
	}
	if got := f.countPrefix("/torrents.php"); got != 2 { // the details page and the .torrent
		t.Fatalf("%d nCore requests, want 2", got)
	}
	// A file without a proper info hash is no answer.
	path := filepath.Join(dir, detailsVersion, "3037290.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(want), []byte("beef"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	c := f.client()
	c.UseDetailsDir(dir)
	if got, err := c.InfoHashByID(context.Background(), "3037290"); err != nil || got != want {
		t.Fatalf("got %q, %v, want %q", got, err, want)
	}
}

// Which torrent owes seeding is unknown then, so no other answer of the page
// may allow a delete.
func TestSeedStatusFailsOnAnOwingRowWithoutAnID(t *testing.T) {
	for name, row := range map[string]string{
		"a time":  fmt.Sprintf(hnrRow, "hnr_all", "abc", "3ó"),
		"no cell": fmt.Sprintf(hnrRowNoCell, "abc"),
	} {
		f := newFake(t)
		f.hitnrun = hnrPage(fmt.Sprintf(hnrRow, "hnr_all", "1", "-"), row)
		if got, err := f.client().SeedStatus(context.Background()); err == nil || got != nil {
			t.Errorf("%s: SeedStatus = %v, %v; want an error", name, got, err)
		}
	}
}

func TestSeedRequiredInfoHashesOtherErrorFails(t *testing.T) {
	f := newFake(t)
	f.hitnrun = hnrPage(fmt.Sprintf(hnrRow, "hnr_all", "77", "1ó"))
	_, err := f.client().SeedRequiredInfoHashes(context.Background())
	var he *httpx.Error
	if !errors.As(err, &he) || he.Message != "Failed to get torrent info hash for nCore ID 77" {
		t.Fatalf("err = %v", err)
	}
}

const hnrRowNoCell = `<div class="hnr_all"><div class="hnr_tname"><a href="torrents.php?action=details&amp;id=%s">x</a></div></div>`

func TestSeedStatusRealFixture(t *testing.T) {
	f := newFake(t)
	f.hitnrun = readFixture(t, "hitnrun.html")
	got, err := f.client().SeedStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	owing := 0
	for id, owes := range got {
		if owes {
			owing++
			if id != "4054824" {
				t.Fatalf("unexpected owing id %s", id)
			}
		}
	}
	if owing != 1 || !got["4054824"] || len(got) < 2 {
		t.Fatalf("status = %v", got)
	}
	if v, ok := got["4038421"]; !ok || v {
		t.Fatalf("4038421 should be present and false: %v", got)
	}
}

func TestSeedStatusRows(t *testing.T) {
	f := newFake(t)
	f.hitnrun = hnrPage(
		fmt.Sprintf(hnrRow, "hnr_all", "1", " - "),
		fmt.Sprintf(hnrRow, "hnr_all", "2", "3ó"),
		fmt.Sprintf(hnrRowNoCell, "3"),
		fmt.Sprintf(hnrRow, "hnr_all", "4", ""),
		fmt.Sprintf(hnrRow, "hnr_all", "5", "-"),
		fmt.Sprintf(hnrRow, "hnr_all2", "5", "2ó"),
		fmt.Sprintf(hnrRow, "hnr_all", "6", "-"),
		fmt.Sprintf(hnrRow, "hnr_all2", "6", "-"),
		fmt.Sprintf(hnrRow, "hnr_all", "abc", "-"), // owes nothing, so it needs no id
	)
	got, err := f.client().SeedStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"1": false, "2": true, "3": true, "4": true, "5": true, "6": false}
	if len(got) != len(want) {
		t.Fatalf("status = %v, want %v", got, want)
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Fatalf("status = %v, want %v", got, want)
		}
	}
}

// nCore lists what must be seeded on one view and everything, also the
// finished torrents, on the other. Owing on either one counts.
func TestSeedStatusReadsBothViews(t *testing.T) {
	f := newFake(t)
	f.hitnrun = hnrPage(
		fmt.Sprintf(hnrRow, "hnr_all", "1", "3ó"),
		fmt.Sprintf(hnrRow, "hnr_all", "2", "3ó"),
		fmt.Sprintf(hnrRow, "hnr_all", "3", "-"),
	)
	f.hitnrunAll = hnrPage(
		fmt.Sprintf(hnrRow, "hnr_all", "2", "-"),
		fmt.Sprintf(hnrRow, "hnr_all", "3", "5p"),
		fmt.Sprintf(hnrRow, "hnr_all", "4", "-"),
	)
	got, err := f.client().SeedStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"1": true, "2": true, "3": true, "4": false}; !maps.Equal(got, want) {
		t.Fatalf("status = %v, want %v", got, want)
	}
	if f.count("/hitnrun.php?showall=false") != 1 || f.count("/hitnrun.php?showall=true") != 1 {
		t.Fatal("each view must be read once")
	}
}

func TestSeedStatusFailsWhenEitherViewDoes(t *testing.T) {
	good := hnrPage(fmt.Sprintf(hnrRow, "hnr_all", "1", "-"))
	const bad = "<html><head><title>nCore | Belépés</title></head></html>"
	for name, views := range map[string][2]string{"must be seeded": {bad, good}, "all": {good, bad}} {
		f := newFake(t)
		f.hitnrun, f.hitnrunAll = views[0], views[1]
		if got, err := f.client().SeedStatus(context.Background()); err == nil || got != nil {
			t.Errorf("%s: got %v, %v; want an error", name, got, err)
		}
	}
}

func TestSeedStatusEmptyAuthenticPage(t *testing.T) {
	f := newFake(t)
	f.hitnrun = hnrPage()
	got, err := f.client().SeedStatus(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %v, err %v", got, err)
	}
}

func TestSeedStatusRejectsNonHitnrunPages(t *testing.T) {
	cases := map[string]struct {
		body string
		code int
	}{
		"login page": {"<html><head><title>nCore | Belépés</title></head><body>" + fmt.Sprintf(hnrRow, "hnr_all", "1", "-") + "</body></html>", 200},
		"no title":   {"<html><body></body></html>", 200},
		"503":        {hnrPage(), 503},
		"404":        {hnrPage(fmt.Sprintf(hnrRow, "hnr_all", "1", "-")), 404},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.hitnrun, f.hitnrunCode = tc.body, tc.code
			c := f.client()
			got, err := c.SeedStatus(context.Background())
			if err == nil || got != nil {
				t.Fatalf("SeedStatus = %v, %v; want error", got, err)
			}
			ids, err2 := c.SeedRequiredIDs(context.Background())
			if err2 == nil || ids != nil {
				t.Fatalf("SeedRequiredIDs = %v, %v; want error", ids, err2)
			}
			for _, e := range []error{err, err2} {
				for _, msg := range []string{fmt.Sprint(e), fmt.Sprintf("%+v", e)} {
					for _, bad := range []string{"Belépés", "hnr_", "mockkey", f.srv.URL} {
						if strings.Contains(msg, bad) {
							t.Fatalf("error leaks %q: %s", bad, msg)
						}
					}
				}
			}
		})
	}
}

func TestSeedRequiredIDsOwingRowWithoutIDIsError(t *testing.T) {
	for name, row := range map[string]string{
		"empty id":   fmt.Sprintf(hnrRow, "hnr_all", "", "1ó"),
		"no numeric": fmt.Sprintf(hnrRow, "hnr_all", "abc", "1ó"),
		"no link":    `<div class="hnr_all"><div class="hnr_ttimespent"><span>1ó</span></div></div>`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.hitnrun = hnrPage(row)
			if ids, err := f.client().SeedRequiredIDs(context.Background()); err == nil {
				t.Fatalf("ids = %v, want error", ids)
			}
		})
	}
	// A finished row without an id is still ignored.
	f := newFake(t)
	f.hitnrun = hnrPage(fmt.Sprintf(hnrRow, "hnr_all", "", "-"), fmt.Sprintf(hnrRow, "hnr_all", "8", "1ó"))
	ids, err := f.client().SeedRequiredIDs(context.Background())
	if err != nil || len(ids) != 1 || ids[0] != "8" {
		t.Fatalf("ids = %v, err = %v", ids, err)
	}
}

// --- IsAccessible ---------------------------------------------------------

func TestIsAccessible(t *testing.T) {
	f := newFake(t)
	c := f.client()
	if !c.IsAccessible(context.Background()) {
		t.Fatal("want accessible")
	}
	f.set(func() { f.pageCode = http.StatusServiceUnavailable })
	if c.IsAccessible(context.Background()) {
		t.Fatal("want not accessible on 503")
	}
	f.set(func() { f.login = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) } })
	c2 := f.client()
	if c2.IsAccessible(context.Background()) {
		t.Fatal("want not accessible when login fails")
	}
}

func TestIsAccessibleLogsLoginCauseNotSecrets(t *testing.T) {
	f := newFake(t)
	f.set(func() { f.login = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) } })
	logs := captureLogs(t)
	if f.client().IsAccessible(context.Background()) {
		t.Fatal("want not accessible")
	}
	out := logs.String()
	if !strings.Contains(out, "no Set-Cookie header received") {
		t.Errorf("login reason missing from logs: %s", out)
	}
	if strings.Contains(out, testPass) {
		t.Errorf("password in logs: %s", out)
	}
}

func TestNewDefaults(t *testing.T) {
	c := New("https://ncore.example", "u", "p")
	if c.HTTP == nil || c.SearchPages == nil || c.DetailPages == nil || c.Torrents == nil || c.Now == nil {
		t.Fatalf("missing defaults: %+v", c)
	}
	if c.HTTP.CheckRedirect == nil || c.HTTP.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("HTTP must not follow redirects")
	}
}

// --- Lenient JSON types ---------------------------------------------------

func TestSearchToleratesUnexpectedFieldTypes(t *testing.T) {
	f := newFake(t)
	r1 := f.result("1", "mentalist.torrent")
	r2 := f.result("2", "one-battle.torrent")
	page := fmt.Sprintf(`{"results":[
		{"torrent_id":"1","category":"hd_hun","release_name":"Release.1","details_url":"x","download_url":%q,"freeleech":0,"imdb_id":"tt1375666","imdb_rating":7.5,"size":"1000","type":"movie","leechers":"1","seeders":"5"},
		{"torrent_id":"2","category":"hd","release_name":"Release.2","details_url":"x","download_url":%q,"freeleech":true,"imdb_id":"tt1375666","imdb_rating":0,"size":"1000","type":"movie","leechers":"1","seeders":"9"}
	],"total_results":"2","onpage":2,"perpage":"25"}`, r1.DownloadURL, r2.DownloadURL)
	f.search = func(w http.ResponseWriter, r *http.Request, p int) { io.WriteString(w, page) }
	c := f.client()
	for i := 0; i < 2; i++ {
		got, err := c.SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if g := ids(got); len(g) != 2 || g[0] != "1" || g[1] != "2" {
			t.Fatalf("ids = %v, want [1 2]", g)
		}
		if got[1].Seeders != 9 || got[1].Category != "hd" || got[1].ReleaseName != "Release.2" {
			t.Fatalf("torrent 2 = %+v", got[1])
		}
	}
	if n := f.countPrefix("/torrents.php?mire="); n != 1 {
		t.Fatalf("page requests = %d, want 1 (accepted page must be cached)", n)
	}
	if !keepSearchPage(nil, []byte(page)) {
		t.Fatal("keepSearchPage disagrees with parsePage")
	}
}

func TestParsePageNumericFields(t *testing.T) {
	p, ok := parsePage([]byte(`{"results":[{"torrent_id":3037290,"category":"hd","release_name":"R","download_url":"https://n/d","seeders":42,"freeleech":1,"imdb_rating":6,"size":123,"leechers":0}],"total_results":75,"onpage":1,"perpage":25}`))
	if !ok {
		t.Fatal("page rejected")
	}
	if p.Total != 75 || len(p.Results) != 1 {
		t.Fatalf("page = %+v", p)
	}
	r := p.Results[0]
	want := SearchResult{TorrentID: "3037290", Category: "hd", ReleaseName: "R", DownloadURL: "https://n/d",
		Seeders: "42", Freeleech: true, IMDBRating: "6", Size: "123", Leechers: "0"}
	if r != want {
		t.Fatalf("result = %+v\nwant     %+v", r, want)
	}
	if tr := NewTorrent(r, &torrentfile.Details{}); tr.Seeders != 42 || tr.SourceID != "3037290" {
		t.Fatalf("torrent = %+v", tr)
	}
}

// --- Parsed torrent details on disk and skipping other episodes ----------

func TestOtherEpisode(t *testing.T) {
	for _, tc := range []struct {
		name string
		skip bool
	}{
		{"Show.S01E02.1080p.WEB.x264-GRP", false},
		{"Show.S01E03.1080p.WEB.x264-GRP", true},
		{"Show.S02E02.1080p.WEB.x264-GRP", true},
		{"show.s01e03.hun", true},
		{"Show.S01.1080p.BluRay", false},
		{"Show.S02.1080p.BluRay", true},
		{"Show.Season.1.1080p", false},
		{"Show.2026.1080p.WEB", false},
		{"Show.S2026.1080p", false},
		{"Show.1080p.HUN", false},
		{"Show.S01-S05.1080p", false},
		{"Show.S03-S05.1080p", false},
		{"Show.S03-05.1080p", false},
		{"Show.S03E01-E10.1080p", false},
		{"Show.S03E01-10.1080p", false},
		{"Show.S01E03E04.1080p", false},
		{"Show.S01E03.E04.1080p", false},
		{"Show.S01E03+04.1080p", false},
		{"Show.S01E03 & E04 1080p", false},
		{"Show.S03 - S05 1080p", false},
		{"Show.S02+S03.1080p", false},
		{"Show S01E03 1080p", true},
		{"Show.S01E03.S01E04.1080p", false},
		{"Show.S02.S03.1080p", false},
		{"Show.S03.S01E02.1080p", false},
		{"Show.S01E03Proper.1080p", false},
		{"Show.Se7en.1080p", false},
		{"", false},
		{"Show.S01E01_02.1080p", false},
		{"Show.S01E01/02.1080p", false},
		{"Show.S01E01.02.03.1080p", false},
		{"Show S01E01 to 08 1080p", false},
		{"Show S01 to 05 1080p", false},
		{"Show.S01.02.03.1080p", false},
		{"Show S01 es 02 evad 1080p", false},
		{"Show.S01E01\u201408.1080p", false},
		{"Show S01E03 1080p", true},
		{"Show.S01E03.720p", true},
		{"Show.S01E03.2026", true},
		{"Show.S01E03.2160p.WEB", true},
	} {
		if got := otherEpisode(tc.name, "1", "2"); got != tc.skip {
			t.Errorf("otherEpisode(%q, 1, 2) = %v, want %v", tc.name, got, tc.skip)
		}
	}
	for _, args := range [][2]string{{"", ""}, {"1", ""}, {"", "2"}, {"x", "2"}, {"1", "y"}} {
		if otherEpisode("Show.S09E09", args[0], args[1]) {
			t.Errorf("otherEpisode with season %q episode %q skipped", args[0], args[1])
		}
	}
	for _, name := range []string{"Show S01 to 05 1080p", "Show.S01.02.03.1080p", "Show S01 es 02 evad 1080p"} {
		if otherEpisode(name, "2", "5") {
			t.Errorf("otherEpisode(%q, 2, 5) skipped a season list", name)
		}
	}
	// Season 0 is the specials: a season pack may hold them, a single episode may not.
	if otherEpisode("Show.S01.1080p.BluRay", "0", "2") || !otherEpisode("Show.S01E03.1080p", "0", "2") {
		t.Error("season 0 request: season-only marker skipped or other episode kept")
	}
	if otherEpisode("Show.S01E02", "01", "002") || !otherEpisode("Show.S01E03", "01", "002") {
		t.Error("leading zeros are not ignored")
	}
}

func TestSeriesSearchDownloadsOnlyMatching(t *testing.T) {
	f := newFake(t)
	names := map[string]string{
		"1": "Show.S01E01.1080p", "2": "Show.S01E02.1080p", "3": "Show.S02.1080p",
		"4": "Show.S01.1080p", "5": "Show.S01-S05.1080p", "6": "Show.1080p",
	}
	var results []SearchResult
	for _, id := range []string{"1", "2", "3", "4", "5", "6"} {
		r := f.result(id, "mentalist.torrent")
		r.ReleaseName = names[id]
		results = append(results, r)
	}
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, len(results), results))
	}
	logs := captureLogs(t)
	got, err := f.client().SearchByIMDb(context.Background(), "tt1", media.Series, "1", "2")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2", "4", "5", "6"}; !slices.Equal(ids(got), want) {
		t.Fatalf("got %v, want %v", ids(got), want)
	}
	for _, id := range []string{"1", "3"} {
		if n := f.count("/torrents.php?action=download&id=" + id + "&key=secretkey" + id); n != 0 {
			t.Errorf("torrent %s was downloaded %d times", id, n)
		}
	}
	if !strings.Contains(logs.String(), "skipped=2") {
		t.Errorf("logs lack skipped=2: %s", logs)
	}

	// Without season and episode nothing is skipped.
	f2 := newFake(t)
	f2.files, f2.search = f.files, f.search
	got, err = f2.client().SearchByTitle(context.Background(), "Show", media.Series, "", "")
	if err != nil || len(got) != 6 {
		t.Fatalf("got %v, %v", ids(got), err)
	}
}

func TestSearchLogsTimings(t *testing.T) {
	f := newFake(t)
	results := []SearchResult{f.result("1", "mentalist.torrent"), f.resultNoFile("2")}
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, 2, results))
	}
	c := f.client()
	c.UseDetailsDir(t.TempDir())
	logs := captureLogs(t)
	if _, err := c.SearchByIMDb(context.Background(), "tt1375666", media.Movie, "", ""); err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, `msg="nCore search"`) {
			line = l
		}
	}
	for _, key := range []string{"level=INFO", "login_ms=", "pages_ms=", "torrents_ms=", "results=2", "skipped=0",
		"from_disk=0", "downloaded=1", "failed=1", "slowest_ms="} {
		if !strings.Contains(line, key) {
			t.Errorf("log line %q lacks %s", line, key)
		}
	}
	for _, secret := range []string{"secretkey", passVal, "tt1375666", "action=download"} {
		if strings.Contains(line, secret) {
			t.Errorf("log line contains %q", secret)
		}
	}
}

func detailsFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func searchTwoMovies(t *testing.T, f *fakeNcore) []SearchResult {
	t.Helper()
	results := []SearchResult{f.result("1", "mentalist.torrent"), f.result("2", "one-battle.torrent")}
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, 2, results))
	}
	return results
}

func TestDetailsSurviveANewClient(t *testing.T) {
	f := newFake(t)
	searchTwoMovies(t, f)
	dir := t.TempDir()
	c := f.client()
	c.UseDetailsDir(dir)
	first, err := c.SearchByIMDb(context.Background(), "tt1", media.Movie, "", "")
	if err != nil || len(first) != 2 {
		t.Fatalf("got %v, %v", first, err)
	}
	if got := f.countPrefix("/torrents.php?action=download"); got != 2 {
		t.Fatalf("first search downloaded %d torrents", got)
	}

	// A new client (a restart) with a fresh cookie jar and memory cache.
	logs := captureLogs(t)
	c2 := f.client()
	c2.UseDetailsDir(dir)
	second, err := c2.SearchByIMDb(context.Background(), "tt1", media.Movie, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.countPrefix("/torrents.php?action=download"); got != 2 {
		t.Fatalf("second search downloaded again: %d requests", got)
	}
	if !slices.Equal(ids(second), []string{"1", "2"}) || second[0].InfoHash != first[0].InfoHash ||
		second[1].Name != first[1].Name || len(second[0].Files) != len(first[0].Files) {
		t.Fatalf("stored details differ: %+v vs %+v", second, first)
	}
	if !strings.Contains(logs.String(), "from_disk=2") || !strings.Contains(logs.String(), "downloaded=0") {
		t.Errorf("logs: %s", logs)
	}
}

func TestStoredDetailsHoldNoSecrets(t *testing.T) {
	f := newFake(t)
	searchTwoMovies(t, f)
	dir := t.TempDir()
	c := f.client()
	c.UseDetailsDir(dir)
	if _, err := c.SearchByIMDb(context.Background(), "tt1", media.Movie, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := detailsFiles(t, dir); !slices.Equal(got, []string{"1.json", "2.json"}) {
		t.Fatalf("files %v", got)
	}
	for _, name := range detailsFiles(t, dir) {
		p := filepath.Join(dir, "v1", name)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"secretkey", "action=download", f.srv.URL, "http"} {
			if strings.Contains(string(b), secret) {
				t.Errorf("%s contains %q", name, secret)
			}
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", name, fi.Mode())
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "v1")); fi.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v", fi.Mode())
	}
	if len(detailsFiles(t, dir)) != 2 {
		t.Error("temporary files left behind")
	}
}

func TestCorruptStoredDetailsAreReplaced(t *testing.T) {
	f := newFake(t)
	searchTwoMovies(t, f)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 1: not JSON, 2: valid JSON without a hash or files.
	os.WriteFile(filepath.Join(dir, "v1", "1.json"), []byte("{not json"), 0o600)
	os.WriteFile(filepath.Join(dir, "v1", "2.json"), []byte(`{"Name":"x"}`), 0o600)
	c := f.client()
	c.UseDetailsDir(dir)
	got, err := c.SearchByIMDb(context.Background(), "tt1", media.Movie, "", "")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	if n := f.countPrefix("/torrents.php?action=download"); n != 2 {
		t.Fatalf("downloads %d, want 2", n)
	}
	for _, id := range []string{"1", "2"} {
		var d torrentfile.Details
		b, _ := os.ReadFile(filepath.Join(dir, "v1", id+".json"))
		if err := json.Unmarshal(b, &d); err != nil || d.InfoHash == "" || len(d.Files) == 0 {
			t.Errorf("%s.json not replaced: %q (%v)", id, b, err)
		}
	}
}

func TestNonNumericIDIsNeverStored(t *testing.T) {
	f := newFake(t)
	r := f.result("../evil", "mentalist.torrent")
	ok := f.result("7", "one-battle.torrent")
	f.search = func(w http.ResponseWriter, _ *http.Request, page int) {
		io.WriteString(w, jsonPage(t, 2, []SearchResult{r, ok}))
	}
	dir := t.TempDir()
	c := f.client()
	c.UseDetailsDir(dir)
	for i := 0; i < 2; i++ {
		got, err := c.SearchByIMDb(context.Background(), "tt1", media.Movie, "", "")
		if err != nil || len(got) != 2 {
			t.Fatalf("got %v, %v", got, err)
		}
	}
	if got := detailsFiles(t, dir); !slices.Equal(got, []string{"7.json"}) {
		t.Fatalf("files %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.json")); err == nil {
		t.Fatal("a file escaped the store directory")
	}
	for _, id := range []string{"", "1a", "-1", " 1", strings.Repeat("1", 21), "１"} {
		if validID(id) {
			t.Errorf("validID(%q)", id)
		}
	}
	if !validID("12345") || !validID(strings.Repeat("9", 20)) {
		t.Error("valid ID rejected")
	}
}

func TestUnwritableDetailsDirStillGivesAList(t *testing.T) {
	f := newFake(t)
	searchTwoMovies(t, f)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := f.client()
	c.UseDetailsDir(filepath.Join(blocker, "sub")) // a directory below a file cannot be made
	logs := captureLogs(t)
	got, err := c.SearchByIMDb(context.Background(), "tt1", media.Movie, "", "")
	if err != nil || !slices.Equal(ids(got), []string{"1", "2"}) {
		t.Fatalf("got %v, %v", ids(got), err)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings, want 1: %s", n, logs)
	}
}

func TestDetailsOrderKeptWithHitsAndMisses(t *testing.T) {
	f := newFake(t)
	results := searchTwoMovies(t, f)
	results = append(results, f.result("3", "mentalist.torrent"), f.result("4", "one-battle.torrent"))
	f.search = func(w http.ResponseWriter, r *http.Request, page int) {
		io.WriteString(w, jsonPage(t, len(results), results))
	}
	dir := t.TempDir()
	// Seed 2 and 4 on disk through a first client.
	seed := f.client()
	seed.UseDetailsDir(dir)
	seedStore := seed.details
	for _, id := range []string{"2", "4"} {
		b := f.files[id]
		d, err := torrentfile.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		if err := seedStore.put(id, d); err != nil {
			t.Fatal(err)
		}
	}
	c := f.client()
	c.UseDetailsDir(dir)
	got, err := c.SearchByIMDb(context.Background(), "tt1", media.Movie, "", "")
	if err != nil || !slices.Equal(ids(got), []string{"1", "2", "3", "4"}) {
		t.Fatalf("got %v, %v", ids(got), err)
	}
	if n := f.countPrefix("/torrents.php?action=download"); n != 2 {
		t.Fatalf("downloads %d, want 2 (only the misses)", n)
	}
}

func TestDetailsStorePrune(t *testing.T) {
	dir := t.TempDir()
	s := newDetailsStore(dir)
	d := &torrentfile.Details{InfoHash: "aa", Name: "n", Files: []torrentfile.File{{Name: "f"}}}
	for _, id := range []string{"1", "2"} {
		if err := s.put(id, d); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-100 * day)
	if err := os.Chtimes(filepath.Join(dir, "v1", "1.json"), old, old); err != nil {
		t.Fatal(err)
	}
	s.prune(time.Now().Add(-90 * day))
	if got := detailsFiles(t, dir); !slices.Equal(got, []string{"2.json"}) {
		t.Fatalf("files after prune: %v", got)
	}
	var nilStore *detailsStore
	nilStore.prune(time.Now()) // a disabled store is a no-op
	if _, ok := nilStore.get("1"); ok || nilStore.put("1", d) != nil {
		t.Error("nil store is not inert")
	}
}

func TestDetailsWithInvalidUTF8AreNotStored(t *testing.T) {
	s := newDetailsStore(t.TempDir())
	bad := "caf\xe9" // Latin-2/Latin-1 byte: JSON would turn it into U+FFFD
	for name, d := range map[string]*torrentfile.Details{
		"name":      {InfoHash: "aa", Name: bad, Files: []torrentfile.File{{Name: "a", Path: "a"}}},
		"file name": {InfoHash: "aa", Name: "ok", Files: []torrentfile.File{{Name: bad, Path: "a"}}},
		"file path": {InfoHash: "aa", Name: "ok", Files: []torrentfile.File{{Name: "a", Path: bad}}},
	} {
		if err := s.put("1", d); err != nil {
			t.Errorf("%s: put = %v", name, err)
		}
		if _, ok := s.get("1"); ok {
			t.Errorf("%s: details with invalid UTF-8 were stored", name)
		}
	}
}

func TestDownloadTorrentRefreshesStoredDetails(t *testing.T) {
	f := newFake(t)
	r := f.result("1", "mentalist.torrent")
	dir := t.TempDir()
	c := f.client()
	c.UseDetailsDir(dir)
	stale := &torrentfile.Details{InfoHash: "stale", Name: "old", Files: []torrentfile.File{{Name: "a", Path: "a", Length: 1}}}
	if err := c.details.put("1", stale); err != nil {
		t.Fatal(err)
	}
	_, d, err := c.DownloadTorrent(context.Background(), r.DownloadURL)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := c.details.get("1")
	if !ok || got.InfoHash != d.InfoHash || got.InfoHash == "stale" {
		t.Fatalf("stored details = %+v, want the fresh %s", got, d.InfoHash)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "v1", "1.json"))
	if strings.Contains(string(b), "secretkey") {
		t.Errorf("stored details hold the passkey: %s", b)
	}
}

// The stored JSON is read back by later versions. When this fails, a field
// of torrentfile.Details changed: bump detailsVersion in store.go too, so old
// files are not read with the new meaning, then update the expected text.
func TestStoredDetailsGolden(t *testing.T) {
	dir := t.TempDir()
	s := newDetailsStore(dir)
	d := &torrentfile.Details{InfoHash: "0123456789abcdef0123456789abcdef01234567", Name: "Show.S01",
		Files: []torrentfile.File{{Name: "a.mkv", Path: "Show.S01/a.mkv", Length: 10, Offset: 0}, {Name: "b.srt", Path: "Show.S01/b.srt", Length: 2, Offset: 10}}}
	if err := s.put("7", d); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, detailsVersion, "7.json"))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"InfoHash":"0123456789abcdef0123456789abcdef01234567","Name":"Show.S01","Files":[{"Name":"a.mkv","Path":"Show.S01/a.mkv","Length":10,"Offset":0},{"Name":"b.srt","Path":"Show.S01/b.srt","Length":2,"Offset":10}]}`
	if string(b) != want {
		t.Fatalf("the stored JSON of torrentfile.Details changed: bump detailsVersion (now %q) and update this test.\ngot  %s\nwant %s", detailsVersion, b, want)
	}
}
