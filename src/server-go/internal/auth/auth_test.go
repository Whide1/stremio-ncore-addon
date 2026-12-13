package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

const aliceToken = "alicesessiontoken000000000000000"

type env struct {
	db  *sql.DB
	a   *Auth
	now time.Time
	r   chi.Router
}

func setup(t *testing.T) *env {
	t.Helper()
	d := dbtest.Fixture(t)
	e := &env{db: d, now: time.Now()}
	e.a = &Auth{
		Users:    &user.Store{DB: d},
		Sessions: &Sessions{DB: d, Now: func() time.Time { return e.now }},
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := UserFrom(r.Context()); u != nil {
			_, _ = w.Write([]byte(u.Username))
		}
	})
	r := chi.NewRouter()
	r.Route("/api", e.a.Routes)
	r.With(e.a.RequireSession(AnyUser)).Get("/any", ok)
	r.With(e.a.RequireSession(AdminOnly)).Get("/admin", ok)
	r.With(e.a.RequireSession(AdminOrSelf)).Get("/users/{userId}", ok)
	r.With(e.a.RequireURLToken(false)).Get("/t/{token}", ok)
	r.With(e.a.RequireURLToken(true)).Get("/at/{token}", ok)
	e.r = r
	return e
}

func (e *env) do(method, path, body, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: cookie})
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func (e *env) login(user, pass string) *httptest.ResponseRecorder {
	return e.do("POST", "/api/login", `{"username":"`+user+`","password":"`+pass+`"}`, "")
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" {
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

func (e *env) expiresAt(t *testing.T, id string) int64 {
	t.Helper()
	var ms int64
	if err := e.db.QueryRow(`SELECT expires_at FROM sessions WHERE id = ?`, id).Scan(&ms); err != nil {
		t.Fatalf("session row: %v", err)
	}
	return ms
}

func TestLoginSetsCookie(t *testing.T) {
	e := setup(t)
	e.now = time.Now()
	w := e.login("admin", "admin-pass")
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("status %d body %q", w.Code, w.Body.String())
	}
	c := sessionCookie(t, w)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie attrs: %+v", c)
	}
	if d := time.Until(c.Expires); d < 19*24*time.Hour || d > 21*24*time.Hour {
		t.Errorf("expiry in %v", d)
	}
	sum := sha256.Sum256([]byte(c.Value))
	ms := e.expiresAt(t, hex.EncodeToString(sum[:]))
	if ms < 1e12 {
		t.Errorf("expires_at %d is not milliseconds", ms)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	e := setup(t)
	w := e.login("admin", "nope")
	if w.Code != 401 || w.Body.String() != "Incorrect credentials" {
		t.Fatalf("status %d body %q", w.Code, w.Body.String())
	}
}

func TestLoginBadBody(t *testing.T) {
	e := setup(t)
	if w := e.do("POST", "/api/login", `{`, ""); w.Code != 400 {
		t.Errorf("malformed: %d", w.Code)
	}
	if w := e.do("POST", "/api/login", `{"username":"a"}`, ""); w.Code != 400 {
		t.Errorf("missing password: %d", w.Code)
	}
}

func TestFixtureSessionAuthenticates(t *testing.T) {
	e := setup(t)
	e.now = time.Now()
	w := e.do("GET", "/any", "", aliceToken)
	if w.Code != 200 || w.Body.String() != "alice" {
		t.Fatalf("status %d body %q", w.Code, w.Body.String())
	}
	if w := e.do("GET", "/any", "", ""); w.Code != 401 || w.Body.Len() != 0 {
		t.Errorf("no cookie: %d %q", w.Code, w.Body.String())
	}
	if w := e.do("GET", "/any", "", "bogus"); w.Code != 401 {
		t.Errorf("bogus: %d", w.Code)
	}
}

func TestExpiredSessionDeleted(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	e.a.Sessions.Now = func() time.Time { return past.Add(-SessionDuration) }
	if _, err := e.a.Sessions.Create(ctx, "expiredtoken", 2); err != nil {
		t.Fatal(err)
	}
	e.a.Sessions.Now = func() time.Time { return time.Now() }
	w := e.do("GET", "/any", "", "expiredtoken")
	if w.Code != 401 {
		t.Fatalf("status %d", w.Code)
	}
	var n int
	_ = e.db.QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, SessionID("expiredtoken")).Scan(&n)
	if n != 0 {
		t.Error("expired row still present")
	}
}

func TestSessionRefresh(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.now = time.Now()
	s, err := e.a.Sessions.Create(ctx, "refreshtoken", 2)
	if err != nil {
		t.Fatal(err)
	}
	orig := s.ExpiresAt.UnixMilli()

	e.now = s.ExpiresAt.Add(-15 * 24 * time.Hour)
	if _, _, err := e.a.Sessions.Validate(ctx, "refreshtoken"); err != nil {
		t.Fatal(err)
	}
	if got := e.expiresAt(t, s.ID); got != orig {
		t.Errorf("15 days left: changed %d -> %d", orig, got)
	}

	e.now = s.ExpiresAt.Add(-5 * 24 * time.Hour)
	got, _, err := e.a.Sessions.Validate(ctx, "refreshtoken")
	if err != nil || got == nil {
		t.Fatalf("validate: %v %v", got, err)
	}
	want := e.now.Add(SessionDuration).UnixMilli()
	if db := e.expiresAt(t, s.ID); db != want || got.ExpiresAt.UnixMilli() != want {
		t.Errorf("5 days left: db %d returned %d want %d", db, got.ExpiresAt.UnixMilli(), want)
	}
}

func TestAdminOnly(t *testing.T) {
	e := setup(t)
	e.now = time.Now()
	if w := e.do("GET", "/admin", "", aliceToken); w.Code != 403 || w.Body.Len() != 0 {
		t.Errorf("alice: %d %q", w.Code, w.Body.String())
	}
	adminTok := e.loginToken(t, "admin", "admin-pass")
	if w := e.do("GET", "/admin", "", adminTok); w.Code != 200 {
		t.Errorf("admin: %d", w.Code)
	}
}

func (e *env) loginToken(t *testing.T, u, p string) string {
	t.Helper()
	return sessionCookie(t, e.login(u, p)).Value
}

func TestAdminOrSelf(t *testing.T) {
	e := setup(t)
	e.now = time.Now()
	cases := []struct {
		tok, path string
		want      int
	}{
		{aliceToken, "/users/2", 200},
		{aliceToken, "/users/1", 403},
		{aliceToken, "/users/abc", 403},
		{e.loginToken(t, "admin", "admin-pass"), "/users/1", 200},
		{e.loginToken(t, "admin", "admin-pass"), "/users/2", 200},
		{e.loginToken(t, "admin", "admin-pass"), "/users/abc", 200},
	}
	for _, c := range cases {
		if w := e.do("GET", c.path, "", c.tok); w.Code != c.want {
			t.Errorf("%s: got %d want %d", c.path, w.Code, c.want)
		}
	}
}

func TestRequireURLToken(t *testing.T) {
	e := setup(t)
	if w := e.do("GET", "/t/aliceapitoken0000000000000000000", "", ""); w.Code != 200 || w.Body.String() != "alice" {
		t.Errorf("alice: %d %q", w.Code, w.Body.String())
	}
	if w := e.do("GET", "/t/bogus", "", ""); w.Code != 401 {
		t.Errorf("bogus: %d", w.Code)
	}
	if w := e.do("GET", "/at/aliceapitoken0000000000000000000", "", ""); w.Code != 403 {
		t.Errorf("admin-only alice: %d", w.Code)
	}
	if w := e.do("GET", "/at/adminapitoken0000000000000000000", "", ""); w.Code != 200 {
		t.Errorf("admin-only admin: %d", w.Code)
	}
}

func TestLogout(t *testing.T) {
	e := setup(t)
	e.now = time.Now()
	w := e.do("POST", "/api/logout", "", aliceToken)
	if w.Code != 204 {
		t.Fatalf("status %d", w.Code)
	}
	var n int
	_ = e.db.QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, SessionID(aliceToken)).Scan(&n)
	if n != 0 {
		t.Error("session row not deleted")
	}
	c := w.Header().Get("Set-Cookie")
	if !strings.Contains(c, "Max-Age=0") || !strings.Contains(c, "Path=/") {
		t.Errorf("Set-Cookie = %q", c)
	}
	if w := e.do("POST", "/api/logout", "", ""); w.Code != 401 {
		t.Errorf("logout without session: %d", w.Code)
	}
}

func TestConcurrentLogins(t *testing.T) {
	e := setup(t)
	var wg sync.WaitGroup
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.login("admin", "admin-pass").Code
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Errorf("login %d: %d", i, c)
		}
	}
}
