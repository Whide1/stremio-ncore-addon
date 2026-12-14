package userapi

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

const aliceToken = "alicesessiontoken000000000000000"

type env struct {
	db *sql.DB
	r  chi.Router
}

func setup(t *testing.T) *env {
	t.Helper()
	d := dbtest.Fixture(t)
	users := &user.Store{DB: d}
	a := &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d, Now: time.Now}}
	r := chi.NewRouter()
	r.Route("/api", a.Routes)
	r.Route("/api/users", Routes(a, users))
	return &env{db: d, r: r}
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

func (e *env) adminCookie(t *testing.T) string {
	t.Helper()
	w := e.do("POST", "/api/login", `{"username":"admin","password":"admin-pass"}`, "")
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" {
			return c.Value
		}
	}
	t.Fatalf("admin login failed: %d %s", w.Code, w.Body)
	return ""
}

func assertJSON(t *testing.T, w *httptest.ResponseRecorder, code int, want string) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("status = %d, want %d (body %q)", w.Code, code, w.Body)
	}
	var got, exp any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body not JSON: %q", w.Body)
	}
	_ = json.Unmarshal([]byte(want), &exp)
	g, _ := json.Marshal(got)
	x, _ := json.Marshal(exp)
	if string(g) != string(x) {
		t.Fatalf("body = %s, want %s", g, x)
	}
}

// assertBody checks the body byte for byte: the UI shows error bodies
// verbatim, so their field order must match the TS server's.
func assertBody(t *testing.T, w *httptest.ResponseRecorder, code int, want string) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("status = %d, want %d (body %q)", w.Code, code, w.Body)
	}
	if got := w.Body.String(); got != want+"\n" {
		t.Fatalf("body = %q, want %q", got, want+"\n")
	}
}

const newUserBody = `{"username":"bob","preferredLanguage":"en","preferredResolutions":["720P"],"password":"bob-pass"}`

func TestListAdminOnly(t *testing.T) {
	e := setup(t)
	if w := e.do("GET", "/api/users", "", ""); w.Code != 401 {
		t.Fatalf("anon = %d", w.Code)
	}
	if w := e.do("GET", "/api/users", "", aliceToken); w.Code != 403 {
		t.Fatalf("alice = %d", w.Code)
	}
	w := e.do("GET", "/api/users", "", e.adminCookie(t))
	if w.Code != 200 {
		t.Fatalf("admin = %d", w.Code)
	}
	var us []user.User
	if err := json.Unmarshal(w.Body.Bytes(), &us); err != nil || len(us) < 2 {
		t.Fatalf("users = %v, %v", us, err)
	}
}

func TestMe(t *testing.T) {
	e := setup(t)
	if w := e.do("GET", "/api/users/me", "", ""); w.Code != 401 {
		t.Fatalf("anon = %d", w.Code)
	}
	w := e.do("GET", "/api/users/me", "", aliceToken)
	var u user.User
	_ = json.Unmarshal(w.Body.Bytes(), &u)
	if w.Code != 200 || u.Username != "alice" {
		t.Fatalf("me = %d %s", w.Code, w.Body)
	}
}

func TestCreate(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	if w := e.do("POST", "/api/users", newUserBody, aliceToken); w.Code != 403 {
		t.Fatalf("alice = %d", w.Code)
	}
	w := e.do("POST", "/api/users", newUserBody, admin)
	var u user.User
	_ = json.Unmarshal(w.Body.Bytes(), &u)
	if w.Code != 201 || u.Username != "bob" || u.Role != user.RoleUser {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	w = e.do("POST", "/api/users", newUserBody, admin)
	assertBody(t, w, 400, `{"success":false,"message":"Username is already taken."}`)
	w = e.do("POST", "/api/users", `{"username":"x","preferredLanguage":"en","preferredResolutions":["720P"]}`, admin)
	if w.Code != 400 || w.Body.String() != "Password is required" {
		t.Fatalf("validate = %d %q", w.Code, w.Body)
	}
}

// The TS server accepts every resolution the filename parser knows, 360P included.
func TestCreateWith360P(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	w := e.do("POST", "/api/users", `{"username":"low","preferredLanguage":"en","preferredResolutions":["360P"],"password":"p"}`, admin)
	if w.Code != 201 {
		t.Fatalf("create = %d %q", w.Code, w.Body)
	}
	w = e.do("GET", "/api/users", "", admin)
	var us []user.User
	if err := json.Unmarshal(w.Body.Bytes(), &us); err != nil {
		t.Fatalf("list = %d %q", w.Code, w.Body)
	}
	for _, u := range us {
		if u.Username == "low" {
			if len(u.PreferredResolutions) != 1 || u.PreferredResolutions[0] != user.R360P {
				t.Fatalf("resolutions = %v", u.PreferredResolutions)
			}
			return
		}
	}
	t.Fatalf("created user not listed: %s", w.Body)
}

func TestBadBodies(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	for _, b := range []string{
		`{not json`,
		`{"username":"x","preferredLanguage":"de","preferredResolutions":["720P"],"password":"p"}`,
		`{"username":"x","preferredLanguage":"en","preferredResolutions":[],"password":"p"}`,
	} {
		if w := e.do("POST", "/api/users", b, admin); w.Code != 400 {
			t.Errorf("%s -> %d", b, w.Code)
		}
	}
}

const profileBody = `{"username":"alice2","preferredLanguage":"hu","preferredResolutions":["1080P"]}`

func TestUpdate(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	w := e.do("PUT", "/api/users/2", profileBody, aliceToken)
	var u user.User
	_ = json.Unmarshal(w.Body.Bytes(), &u)
	if w.Code != 200 || u.Username != "alice2" || u.PreferredLanguage != "hu" {
		t.Fatalf("self = %d %s", w.Code, w.Body)
	}
	if w := e.do("PUT", "/api/users/1", profileBody, aliceToken); w.Code != 403 {
		t.Fatalf("other = %d", w.Code)
	}
	if w := e.do("PUT", "/api/users/2", profileBody, admin); w.Code != 200 {
		t.Fatalf("admin = %d", w.Code)
	}
	// validation precedes lookup
	if w := e.do("PUT", "/api/users/999", `{}`, admin); w.Code != 400 {
		t.Fatalf("validate-first = %d", w.Code)
	}
	assertBody(t, e.do("PUT", "/api/users/999", profileBody, admin), 404, `{"message":"User not found"}`)
}

func TestNonNumericUserID(t *testing.T) {
	e := setup(t)
	assertBody(t, e.do("PUT", "/api/users/abc", profileBody, e.adminCookie(t)), 404, `{"message":"User not found"}`)
}

func TestUpdatePassword(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	w := e.do("PUT", "/api/users/2/password", `{"password":"new-pass"}`, aliceToken)
	assertJSON(t, w, 200, `{"message":"Password updated successfully"}`)
	if w := e.do("POST", "/api/login", `{"username":"alice","password":"new-pass"}`, ""); w.Code != 200 {
		t.Fatalf("login new = %d", w.Code)
	}
	w = e.do("PUT", "/api/users/2/password", `{"password":""}`, admin)
	if w.Code != 400 || w.Body.String() != "Password is required" {
		t.Fatalf("empty = %d %q", w.Code, w.Body)
	}
	assertBody(t, e.do("PUT", "/api/users/999/password", `{"password":"x"}`, admin), 404, `{"message":"User not found"}`)
}

func TestRotateToken(t *testing.T) {
	e := setup(t)
	w := e.do("PUT", "/api/users/2/token", "", aliceToken)
	var b struct{ APIToken string }
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 200 || len(b.APIToken) != 32 {
		t.Fatalf("rotate = %d %s", w.Code, w.Body)
	}
	assertBody(t, e.do("PUT", "/api/users/999/token", "", e.adminCookie(t)), 404, `{"message":"User not found"}`)
}

func TestDelete(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	if w := e.do("DELETE", "/api/users/2", "", aliceToken); w.Code != 403 {
		t.Fatalf("alice = %d", w.Code)
	}
	assertBody(t, e.do("DELETE", "/api/users/999", "", admin), 404, `{"message":"User not found"}`)
	assertBody(t, e.do("DELETE", "/api/users/1", "", admin), 400, `{"message":"Cannot delete an admin user."}`)
	assertJSON(t, e.do("DELETE", "/api/users/2", "", admin), 200, `{"message":"User deleted successfully"}`)
}

func TestDeleteUserCascadesSessions(t *testing.T) {
	e := setup(t)
	admin := e.adminCookie(t)
	if w := e.do("POST", "/api/login", `{"username":"alice","password":"alice-pass"}`, ""); w.Code != 200 {
		t.Fatalf("login = %d", w.Code)
	}
	var n int
	_ = e.db.QueryRow(`SELECT count(*) FROM sessions WHERE user_id = ?`, 2).Scan(&n)
	if n == 0 {
		t.Fatal("expected alice sessions before delete")
	}
	if w := e.do("DELETE", "/api/users/2", "", admin); w.Code != 200 {
		t.Fatalf("delete = %d", w.Code)
	}
	_ = e.db.QueryRow(`SELECT count(*) FROM sessions WHERE user_id = ?`, 2).Scan(&n)
	if n != 0 {
		t.Fatalf("sessions left = %d", n)
	}
}

func TestUpdateConflictHidesDBError(t *testing.T) {
	e := setup(t)
	w := e.do("PUT", "/api/users/2", `{"username":"admin","preferredLanguage":"en","preferredResolutions":["720P"]}`, e.adminCookie(t))
	if w.Code != 500 || w.Body.String() != "Failed to update user" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}
