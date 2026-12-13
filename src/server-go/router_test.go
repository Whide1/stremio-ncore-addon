package main

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/config"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

func testRouter(t *testing.T) http.Handler {
	t.Helper()
	d := dbtest.Memory(t)
	users := &user.Store{DB: d}
	return newRouter(Deps{
		Auth:     &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Users:    users,
		Config:   &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"},
		Torbox:   &torbox.Client{BaseURL: "http://127.0.0.1:1"},
		Ncore:    ncore.New("http://127.0.0.1:1", "u", "p"),
		Cinemeta: &stream.Cinemeta{BaseURL: "http://127.0.0.1:1"},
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

func TestUnknownRouteIs404(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nope", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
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
		`"downloadTarget":"local","torboxApiKey":"","admin":{"username":"root","password":"root-pass",` +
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
	})
}
