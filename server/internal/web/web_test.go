package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const indexHTML = `<!doctype html><title>app</title>`

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte(indexHTML)},
		"assets/app-abc123.js": {Data: []byte(`console.log("app")`)},
		"favicon.ico":          {Data: []byte("ico")},
	}
}

func serve(t *testing.T, fsys fs.FS, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(fsys).ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestIndexIsNoCache(t *testing.T) {
	rec := serve(t, testFS(), http.MethodGet, "/")
	if rec.Code != http.StatusOK || rec.Body.String() != indexHTML {
		t.Fatalf("/ = %d %q", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Errorf("Content-Type = %q", got)
	}
}

func TestDeepLinksServeIndex(t *testing.T) {
	for _, p := range []string{"/settings", "/torrents/x", "/index.html"} {
		rec := serve(t, testFS(), http.MethodGet, p)
		if rec.Code != http.StatusOK || rec.Body.String() != indexHTML {
			t.Errorf("%s = %d %q", p, rec.Code, rec.Body)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s Cache-Control = %q", p, got)
		}
	}
}

func TestAssetIsImmutable(t *testing.T) {
	rec := serve(t, testFS(), http.MethodGet, "/assets/app-abc123.js")
	if rec.Code != http.StatusOK || rec.Body.String() != `console.log("app")` {
		t.Fatalf("asset = %d %q", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/javascript") {
		t.Errorf("Content-Type = %q, want text/javascript", got)
	}
}

func TestMissingAssetIs404(t *testing.T) {
	for _, p := range []string{"/assets/missing.js", "/assets/", "/assets"} {
		rec := serve(t, testFS(), http.MethodGet, p)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), indexHTML) {
			t.Errorf("%s = %d %q, want 404", p, rec.Code, rec.Body)
		}
	}
}

func TestRootFileIsServed(t *testing.T) {
	rec := serve(t, testFS(), http.MethodGet, "/favicon.ico")
	if rec.Code != http.StatusOK || rec.Body.String() != "ico" {
		t.Fatalf("favicon = %d %q", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "" {
		t.Errorf("Cache-Control = %q, want none", got)
	}
}

func TestHeadHasNoBody(t *testing.T) {
	srv := httptest.NewServer(Handler(testFS()))
	defer srv.Close()
	for _, p := range []string{"/settings", "/assets/app-abc123.js"} {
		resp, err := http.Head(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ContentLength == 0 {
			t.Errorf("HEAD %s = %d, length %d", p, resp.StatusCode, resp.ContentLength)
		}
	}
}

func TestNoTraversal(t *testing.T) {
	// A file one level up, as the real dist sits next to web.go.
	fsys := fstest.MapFS{
		"dist/index.html": {Data: []byte(indexHTML)},
		"go.mod":          {Data: []byte("module secret")},
	}
	sub, err := fs.Sub(fsys, "dist")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(sub)
	for _, p := range []string{"/../go.mod", "/%2e%2e/go.mod", "/assets/../../go.mod", "/..%2fgo.mod"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = mustUnescape(t, p)
		req.URL.RawPath = p
		h.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s served a file outside the FS: %d %q", p, rec.Code, rec.Body)
		}
	}
}

func mustUnescape(t *testing.T, p string) string {
	t.Helper()
	r := strings.NewReplacer("%2e", ".", "%2f", "/")
	return r.Replace(p)
}

func TestPostIs405(t *testing.T) {
	rec := serve(t, testFS(), http.MethodPost, "/settings")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q", got)
	}
}

func TestNotBuiltIs503(t *testing.T) {
	fsys := fstest.MapFS{".gitkeep": {Data: nil}}
	for _, p := range []string{"/", "/settings"} {
		rec := serve(t, fsys, http.MethodGet, p)
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "frontend not built: run pnpm build:client" {
			t.Errorf("%s = %d %q", p, rec.Code, rec.Body)
		}
	}
}

func TestFilesHasDist(t *testing.T) {
	// The real embed: .gitkeep is always there, even before a client build.
	if _, err := fs.Stat(Files(), ".gitkeep"); err != nil {
		t.Fatalf("Files() lacks .gitkeep: %v", err)
	}
}
