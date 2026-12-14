package web

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// backend is a stand-in client container that records what it receives.
type backend struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func newBackend(t *testing.T) *backend {
	t.Helper()
	b := &backend{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.reqs = append(b.reqs, r)
		b.mu.Unlock()
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, "<title>app</title>")
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *backend) seen() []*http.Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*http.Request(nil), b.reqs...)
}

func handlerFor(t *testing.T, rawURL string, logs io.Writer) http.Handler {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return Handler(u, slog.New(slog.NewTextHandler(logs, nil)))
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProxyServesBackend(t *testing.T) {
	b := newBackend(t)
	h := handlerFor(t, b.URL, io.Discard)

	rec := serve(h, httptest.NewRequest(http.MethodGet, "/settings?tab=a&x=1", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "<title>app</title>" {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	reqs := b.seen()
	if len(reqs) != 1 || reqs[0].URL.Path != "/settings" || reqs[0].URL.RawQuery != "tab=a&x=1" {
		t.Fatalf("backend saw %v", reqs)
	}
}

func TestProxyStripsCredentials(t *testing.T) {
	b := newBackend(t)
	h := handlerFor(t, b.URL, io.Discard)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", "a=b")
	req.Header.Set("Authorization", "Bearer x")

	serve(h, req)

	reqs := b.seen()
	if len(reqs) != 1 {
		t.Fatalf("backend saw %d requests", len(reqs))
	}
	for _, name := range []string{"Cookie", "Authorization"} {
		if v := reqs[0].Header.Values(name); len(v) != 0 {
			t.Errorf("backend got %s: %v", name, v)
		}
	}
}

func TestProxyMethods(t *testing.T) {
	b := newBackend(t)
	h := handlerFor(t, b.URL, io.Discard)

	if rec := serve(h, httptest.NewRequest(http.MethodHead, "/", nil)); rec.Code != http.StatusOK {
		t.Errorf("HEAD = %d", rec.Code)
	}
	if n := len(b.seen()); n != 1 {
		t.Fatalf("backend saw %d requests after HEAD, want 1", n)
	}
	for _, m := range []string{http.MethodPost, http.MethodDelete} {
		rec := serve(h, httptest.NewRequest(m, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s = %d Allow %q", m, rec.Code, rec.Header().Get("Allow"))
		}
	}
	if n := len(b.seen()); n != 1 {
		t.Errorf("backend saw %d requests, want 1", n)
	}
}

func TestProxyBackendDown(t *testing.T) {
	b := newBackend(t)
	closed := b.URL
	b.Close()
	var logs bytes.Buffer
	h := handlerFor(t, closed, &logs)
	req := httptest.NewRequest(http.MethodGet, "/settings?secret=1", nil)
	req.Header.Set("Cookie", "session=topsecret")

	start := time.Now()
	rec := serve(h, req)

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %v", elapsed)
	}
	if rec.Code != http.StatusBadGateway || rec.Body.String() != "web UI unavailable" {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings logged: %s", n, logs.String())
	}
	for _, leak := range []string{"topsecret", "secret=1"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("log leaks %q: %s", leak, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "/settings") {
		t.Errorf("log lacks the path: %s", logs.String())
	}
}

func TestNotConfigured(t *testing.T) {
	h := Handler(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := serve(h, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "web UI not configured: set CLIENT_URL" {
		t.Errorf("got %d %q", rec.Code, rec.Body)
	}
}
