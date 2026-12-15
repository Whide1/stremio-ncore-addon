package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatic(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "assets"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "index.html"), []byte("<title>app</title>"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "logo.svg"), []byte("<svg/>"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "assets", "app-abc.js"), []byte("js"), 0o644))
	h := Static(dir)

	cases := []struct {
		method, path string
		status       int
		body, cache  string
	}{
		{"GET", "/", 200, "<title>app</title>", "no-cache"},
		{"GET", "/settings/users", 200, "<title>app</title>", "no-cache"},
		{"GET", "/logo.svg", 200, "<svg/>", "no-cache"},
		{"GET", "/assets/app-abc.js", 200, "js", "public, max-age=31536000, immutable"},
		{"GET", "/assets/missing.js", 404, "404 page not found", ""},
		{"GET", "/assets/../index.html", 200, "<title>app</title>", "no-cache"},
		{"GET", "/assets", 200, "<title>app</title>", "no-cache"},
		{"POST", "/", 405, "Method Not Allowed", ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Errorf("%s %s = %d %q, want %d %q", tc.method, tc.path, rec.Code, rec.Body.String(), tc.status, tc.body)
		}
		if got := rec.Header().Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s %s Cache-Control = %q, want %q", tc.method, tc.path, got, tc.cache)
		}
	}
}

func TestStaticWithoutBuild(t *testing.T) {
	rec := httptest.NewRecorder()
	Static(t.TempDir()).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "WEB_DIR") {
		t.Errorf("got %d %q", rec.Code, rec.Body.String())
	}
}
