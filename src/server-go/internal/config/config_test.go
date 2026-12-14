package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

const aliceToken = "alicesessiontoken000000000000000"

type fakeKV struct {
	ok    bool
	err   error
	calls []string
}

func (f *fakeKV) ValidateKey(_ context.Context, key string) (bool, error) {
	f.calls = append(f.calls, key)
	return f.ok, f.err
}

type fakeNcore struct{ ok bool }

func (f *fakeNcore) IsAccessible(context.Context) bool { return f.ok }

type env struct {
	nc      *fakeNcore
	db      *sql.DB
	r       chi.Router
	kv      *fakeKV
	changes []*Config
}

func setup(t *testing.T, d *sql.DB) *env {
	t.Helper()
	users := &user.Store{DB: d}
	a := &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d, Now: time.Now}}
	store := &Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	e := &env{db: d, kv: &fakeKV{ok: true}, nc: &fakeNcore{ok: true}}
	e.r = chi.NewRouter()
	e.r.Route("/api", func(r chi.Router) {
		a.Routes(r)
		Routes(a, store, e.kv, func(c *Config) { e.changes = append(e.changes, c) })(r)
		IssuesRoute(a, store, e.kv, e.nc)(r)
	})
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

func (e *env) adminCookie(t *testing.T, user, pass string) string {
	t.Helper()
	w := e.do("POST", "/api/login", `{"username":"`+user+`","password":"`+pass+`"}`, "")
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" {
			return c.Value
		}
	}
	t.Fatalf("login failed: %d %s", w.Code, w.Body)
	return ""
}

func expect(t *testing.T, w *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if w.Code != code || (body != "" && strings.TrimSpace(w.Body.String()) != body) {
		t.Fatalf("got %d %q, want %d %q", w.Code, w.Body, code, body)
	}
}

func setupBody(mod func(m map[string]any)) string {
	m := map[string]any{
		"localIp":            "10.0.0.5",
		"remoteUrl":          "",
		"deleteAfterHitnrun": map[string]any{"enabled": true, "cron": "0 3 * * *"},
		"downloadTarget":     "local",
		"torboxApiKey":       "",
		"admin": map[string]any{
			"username": "root", "password": "root-pass",
			"preferredLanguage": "en", "preferredResolutions": []string{"1080P"},
		},
	}
	if mod != nil {
		mod(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestFixtureConfig(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	w := e.do("GET", "/api/config", "", aliceToken)
	expect(t, w, 200, "")
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["localUrl"] != "https://192-168-1-10.local-ip.medicmobile.org:3443" ||
		m["deleteAfterHitnrun"] != true || m["remoteUrl"] != nil || m["hasTorboxApiKey"] != false {
		t.Fatalf("unexpected config %v", m)
	}
	if _, ok := m["torboxApiKey"]; ok {
		t.Fatal("torboxApiKey leaked")
	}
	expect(t, e.do("GET", "/api/config", "", ""), 401, "")
}

func TestGetMissing(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	if _, err := e.db.Exec(`DELETE FROM configuration`); err != nil {
		t.Fatal(err)
	}
	expect(t, e.do("GET", "/api/config", "", aliceToken), 404, "")
}

func TestLocalURLPort443(t *testing.T) {
	if got := LocalURL("1.2.3.4", 443, "h.example"); got != "https://1-2-3-4.h.example" {
		t.Fatal(got)
	}
}

func TestSetupFlow(t *testing.T) {
	e := setup(t, dbtest.Memory(t))
	expect(t, e.do("GET", "/api/config/is-configured", "", ""), 200, `{"isConfigured":false}`)
	expect(t, e.do("POST", "/api/config", setupBody(nil), ""), 201, `{"message":"Setup completed successfully."}`)
	expect(t, e.do("GET", "/api/config/is-configured", "", ""), 200, `{"isConfigured":true}`)
	if e.adminCookie(t, "root", "root-pass") == "" {
		t.Fatal("no cookie")
	}
	expect(t, e.do("POST", "/api/config", setupBody(nil), ""), 400, "Config already exists.")
	if len(e.changes) != 1 || e.changes[0].LocalIP != "10.0.0.5" {
		t.Fatalf("onChange = %v", e.changes)
	}
}

func TestSetupValidation(t *testing.T) {
	tests := []struct {
		name string
		mod  func(m map[string]any)
		code int
		msg  string
	}{
		{"bad ip", func(m map[string]any) { m["localIp"] = "300.1.1.1" }, 400, "Invalid IPv4 address"},
		{"bad url", func(m map[string]any) { m["remoteUrl"] = "not a url" }, 400, "Invalid URL"},
		{"bad cron", func(m map[string]any) {
			m["deleteAfterHitnrun"] = map[string]any{"enabled": true, "cron": "not a cron"}
		}, 400, "Invalid cron expression"},
		{"descriptor cron", func(m map[string]any) {
			m["deleteAfterHitnrun"] = map[string]any{"enabled": true, "cron": "@daily"}
		}, 400, "Invalid cron expression"},
		{"six field cron", func(m map[string]any) {
			m["deleteAfterHitnrun"] = map[string]any{"enabled": true, "cron": "0 0 3 * * *"}
		}, 400, "Invalid cron expression"},
		{"torbox no key", func(m map[string]any) { m["downloadTarget"] = "torbox" }, 400, "TorBox API key is required."},
		{"disabled bad cron", func(m map[string]any) {
			m["deleteAfterHitnrun"] = map[string]any{"enabled": false, "cron": "not a cron"}
		}, 201, ""},
		{"invalid key", func(m map[string]any) { m["downloadTarget"] = "torbox"; m["torboxApiKey"] = "bad" }, 400, "Invalid TorBox API key."},
		{"username taken", func(m map[string]any) { m["admin"].(map[string]any)["username"] = "admin" }, 400, "Username is already taken."},
		{"malformed", nil, 400, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t, dbtest.Fixture(t))
			if _, err := e.db.Exec(`DELETE FROM configuration`); err != nil {
				t.Fatal(err)
			}
			e.kv.ok = tt.name != "invalid key"
			body := "{nope"
			if tt.mod != nil {
				body = setupBody(tt.mod)
			}
			w := e.do("POST", "/api/config", body, "")
			if tt.msg != "" {
				expect(t, w, tt.code, tt.msg)
			} else {
				expect(t, w, tt.code, "")
			}
			if tt.code == 400 {
				var n int
				_ = e.db.QueryRow(`SELECT COUNT(*) FROM configuration`).Scan(&n)
				if n != 0 {
					t.Fatal("config row written on failure")
				}
			}
		})
	}
}

func TestSetupRollsBackOnUserFailure(t *testing.T) {
	d := dbtest.Fixture(t)
	e := setup(t, d)
	if _, err := d.Exec(`DELETE FROM configuration`); err != nil {
		t.Fatal(err)
	}
	// Force the user insert to fail after the config insert.
	if _, err := d.Exec(`CREATE TRIGGER fail_user BEFORE INSERT ON users BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	w := e.do("POST", "/api/config", setupBody(nil), "")
	expect(t, w, 500, "Failed to save configuration or create admin user")
	if strings.Contains(w.Body.String(), "boom") {
		t.Fatal("internal error leaked")
	}
	var n int
	_ = d.QueryRow(`SELECT COUNT(*) FROM configuration`).Scan(&n)
	if n != 0 {
		t.Fatal("config row not rolled back")
	}
}

func putBody(target, key string) string {
	return `{"localIp":"10.0.0.9","remoteUrl":"https://x.example","deleteAfterHitnrun":{"enabled":false,"cron":"0 1 * * *"},"downloadTarget":"` + target + `","torboxApiKey":"` + key + `"}`
}

func TestUpdateKeepsTorboxKey(t *testing.T) {
	d := dbtest.Fixture(t)
	e := setup(t, d)
	if _, err := d.Exec(`UPDATE configuration SET torbox_api_key = 'k1'`); err != nil {
		t.Fatal(err)
	}
	admin := e.adminCookie(t, "admin", "admin-pass")
	w := e.do("PUT", "/api/config", putBody("torbox", ""), admin)
	expect(t, w, 200, "")
	if len(e.kv.calls) != 1 || e.kv.calls[0] != "k1" {
		t.Fatalf("calls = %v", e.kv.calls)
	}
	var stored string
	_ = d.QueryRow(`SELECT torbox_api_key FROM configuration`).Scan(&stored)
	if stored != "k1" {
		t.Fatalf("stored = %q", stored)
	}
	var c Config
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	if !c.HasTorboxAPIKey || c.LocalIP != "10.0.0.9" || c.RemoteURL == nil || len(e.changes) != 1 {
		t.Fatalf("config = %+v changes=%d", c, len(e.changes))
	}
}

func TestUpdateLocalSkipsValidator(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	expect(t, e.do("PUT", "/api/config", putBody("local", "zzz"), e.adminCookie(t, "admin", "admin-pass")), 200, "")
	if len(e.kv.calls) != 0 {
		t.Fatalf("calls = %v", e.kv.calls)
	}
}

func TestUpdateTorboxNoKey(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	expect(t, e.do("PUT", "/api/config", putBody("torbox", ""), e.adminCookie(t, "admin", "admin-pass")), 400, "TorBox API key is required.")
}

func TestUpdateInvalidKey(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	admin := e.adminCookie(t, "admin", "admin-pass")
	e.kv.ok = false
	expect(t, e.do("PUT", "/api/config", putBody("torbox", "k2"), admin), 400, "Invalid TorBox API key.")
	e.kv.err = httpx.Errorf(502, "Could not reach TorBox to verify the API key.")
	expect(t, e.do("PUT", "/api/config", putBody("torbox", "k2"), admin), 502, "Could not reach TorBox to verify the API key.")
}

func TestUpdateRequiresAdmin(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	expect(t, e.do("PUT", "/api/config", putBody("local", ""), aliceToken), 403, "")
	expect(t, e.do("PUT", "/api/config", putBody("local", ""), ""), 401, "")
}

func TestUpdateMissingConfig(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	admin := e.adminCookie(t, "admin", "admin-pass")
	_, _ = e.db.Exec(`DELETE FROM configuration`)
	expect(t, e.do("PUT", "/api/config", putBody("local", ""), admin), 404, "Addon configuration is missing.")
}

func TestOnChangeCalled(t *testing.T) {
	e := setup(t, dbtest.Memory(t))
	expect(t, e.do("POST", "/api/config", setupBody(nil), ""), 201, "")
	expect(t, e.do("PUT", "/api/config", putBody("local", ""), e.adminCookie(t, "root", "root-pass")), 200, "")
	if len(e.changes) != 2 || e.changes[1].LocalIP != "10.0.0.9" {
		t.Fatalf("changes = %v", e.changes)
	}
}

// PUT /api/config hands the saved configuration to onChange (the scheduler
// reschedules from it); a rejected PUT does not call it.
func TestUpdateCallsOnChangeWithUpdatedConfig(t *testing.T) {
	e := setup(t, dbtest.Fixture(t))
	admin := e.adminCookie(t, "admin", "admin-pass")
	body := `{"localIp":"10.0.0.7","remoteUrl":null,"deleteAfterHitnrun":{"enabled":true,"cron":"30 4 * * *"},"downloadTarget":"local","torboxApiKey":""}`
	expect(t, e.do("PUT", "/api/config", body, admin), 200, "")
	if len(e.changes) != 1 {
		t.Fatalf("onChange called %d times, want 1", len(e.changes))
	}
	c := e.changes[0]
	if c == nil || c.LocalIP != "10.0.0.7" || !c.DeleteAfterHitnrun || c.DeleteAfterHitnrunCron != "30 4 * * *" || c.DownloadTarget != TargetLocal {
		t.Fatalf("onChange got %+v", c)
	}

	expect(t, e.do("PUT", "/api/config", putBody("torbox", ""), admin), 400, "TorBox API key is required.")
	if len(e.changes) != 1 {
		t.Fatalf("rejected PUT called onChange: %d calls", len(e.changes))
	}
}

func TestConcurrentSetupCreatesOnce(t *testing.T) {
	e := setup(t, dbtest.Memory(t))
	const n = 8
	codes := make([]int, n)
	bodies := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := setupBody(func(m map[string]any) {
				m["admin"].(map[string]any)["username"] = fmt.Sprintf("root%d", i)
			})
			w := e.do("POST", "/api/config", body, "")
			codes[i], bodies[i] = w.Code, w.Body.String()
		}()
	}
	wg.Wait()
	created := 0
	for i := range codes {
		switch {
		case codes[i] == 201:
			created++
		case codes[i] != 400 || bodies[i] != "Config already exists.":
			t.Errorf("request %d = %d %q", i, codes[i], bodies[i])
		}
	}
	if created != 1 {
		t.Errorf("created = %d, want 1", created)
	}
	var cfgs, admins int
	_ = e.db.QueryRow(`SELECT count(*) FROM configuration`).Scan(&cfgs)
	_ = e.db.QueryRow(`SELECT count(*) FROM users`).Scan(&admins)
	if cfgs != 1 || admins != 1 {
		t.Errorf("configs = %d, users = %d, want 1 and 1", cfgs, admins)
	}
}

func TestIssues(t *testing.T) {
	t.Run("unauthenticated", func(t *testing.T) {
		e := setup(t, dbtest.Fixture(t))
		expect(t, e.do("GET", "/api/config/issues", "", ""), 401, "")
	})
	t.Run("local target", func(t *testing.T) {
		e := setup(t, dbtest.Fixture(t))
		expect(t, e.do("GET", "/api/config/issues", "", aliceToken), 200, `{"isNcoreOk":true,"isTorboxOk":null}`)
		if len(e.kv.calls) != 0 {
			t.Fatal("validator called for local target")
		}
	})
	t.Run("ncore down", func(t *testing.T) {
		e := setup(t, dbtest.Fixture(t))
		e.nc.ok = false
		expect(t, e.do("GET", "/api/config/issues", "", aliceToken), 200, `{"isNcoreOk":false,"isTorboxOk":null}`)
	})
	torbox := []struct {
		name string
		key  string
		ok   bool
		err  error
		want string
	}{
		{"valid key", "K", true, nil, `{"isNcoreOk":true,"isTorboxOk":true}`},
		{"invalid key", "K", false, nil, `{"isNcoreOk":true,"isTorboxOk":false}`},
		{"validator error", "K", true, errors.New("boom"), `{"isNcoreOk":true,"isTorboxOk":false}`},
		{"missing key", "", true, nil, `{"isNcoreOk":true,"isTorboxOk":false}`},
	}
	for _, tt := range torbox {
		t.Run("torbox "+tt.name, func(t *testing.T) {
			e := setup(t, dbtest.Fixture(t))
			if _, err := e.db.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, tt.key); err != nil {
				t.Fatal(err)
			}
			e.kv.ok, e.kv.err = tt.ok, tt.err
			expect(t, e.do("GET", "/api/config/issues", "", aliceToken), 200, tt.want)
			if tt.key == "" && len(e.kv.calls) != 0 {
				t.Fatal("validator called without a key")
			}
		})
	}
}
