package playback

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

type fakeAdmin struct {
	stats        []torrentstore.Summary
	unnecessary  []torrentstore.Unnecessary
	result       torrentstore.DeleteResult
	deleteErr    error
	deleted      []string
	statsCalls   int
	unnecCalls   int
	delUnnecCall int
}

func (f *fakeAdmin) Stats(context.Context) ([]torrentstore.Summary, error) {
	f.statsCalls++
	return f.stats, nil
}

func (f *fakeAdmin) Unnecessary(context.Context) ([]torrentstore.Unnecessary, error) {
	f.unnecCalls++
	return f.unnecessary, nil
}

func (f *fakeAdmin) DeleteUnnecessary(context.Context) (torrentstore.DeleteResult, error) {
	f.delUnnecCall++
	return f.result, nil
}

func (f *fakeAdmin) Delete(_ context.Context, h string) error {
	f.deleted = append(f.deleted, h)
	return f.deleteErr
}

type fakeTorboxStats struct {
	stats       []torrentstore.Summary
	err         error
	calls       int
	unnecessary []torrentstore.Unnecessary
	result      torrentstore.DeleteResult
	deleteErr   error
	unnecCalls  int
	delUnnec    int
	deleted     []string
}

func (f *fakeTorboxStats) Unnecessary(context.Context) ([]torrentstore.Unnecessary, error) {
	f.unnecCalls++
	return f.unnecessary, f.err
}

func (f *fakeTorboxStats) DeleteUnnecessary(context.Context) (torrentstore.DeleteResult, error) {
	f.delUnnec++
	return f.result, f.err
}

func (f *fakeTorboxStats) Delete(_ context.Context, h string) error {
	f.deleted = append(f.deleted, h)
	return f.deleteErr
}

func (f *fakeTorboxStats) Stats(context.Context) ([]torrentstore.Summary, error) {
	f.calls++
	return f.stats, f.err
}

type adminEnv struct {
	db *sql.DB
	r  chi.Router
	f  *fakeAdmin
	tb *fakeTorboxStats
}

func adminSetup(t *testing.T) *adminEnv {
	t.Helper()
	d := dbtest.Fixture(t)
	users := &user.Store{DB: d}
	a := &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d, Now: time.Now}}
	cfg := &config.Store{DB: d, Users: users}
	f := &fakeAdmin{}
	tb := &fakeTorboxStats{}
	r := chi.NewRouter()
	r.Route("/api", func(r chi.Router) {
		a.Routes(r)
		adminRoutes(a, cfg, f, tb)(r)
	})
	return &adminEnv{db: d, r: r, f: f, tb: tb}
}

func (e *adminEnv) do(method, path, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: cookie})
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func (e *adminEnv) login(t *testing.T, name, pass string) string {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"`+name+`","password":"`+pass+`"}`))
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" {
			return c.Value
		}
	}
	t.Fatalf("login %s failed: %d %s", name, w.Code, w.Body)
	return ""
}

func (e *adminEnv) setTarget(t *testing.T, target string) {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE configuration SET download_target = ?`, target); err != nil {
		t.Fatal(err)
	}
}

func TestAdminRoutesRequireAdmin(t *testing.T) {
	e := adminSetup(t)
	user := e.login(t, "alice", "alice-pass")
	for _, rt := range [][2]string{
		{"GET", "/api/torrents"}, {"GET", "/api/torrents/unnecessary"},
		{"DELETE", "/api/torrents/unnecessary"}, {"DELETE", "/api/torrents/abc"},
	} {
		if w := e.do(rt[0], rt[1], ""); w.Code != 401 {
			t.Errorf("%v anonymous = %d, want 401", rt, w.Code)
		}
		if w := e.do(rt[0], rt[1], user); w.Code != 403 {
			t.Errorf("%v user = %d, want 403", rt, w.Code)
		}
	}
	if e.f.statsCalls+e.f.unnecCalls+e.f.delUnnecCall+len(e.f.deleted) != 0 {
		t.Error("store was called")
	}
}

func TestListTorrents(t *testing.T) {
	e := adminSetup(t)
	e.f.stats = []torrentstore.Summary{{InfoHash: "info-hash", Name: "Example"}}
	w := e.do("GET", "/api/torrents", e.login(t, "admin", "admin-pass"))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"infoHash":"info-hash"`) {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	e.f.stats = nil
	w = e.do("GET", "/api/torrents", e.login(t, "admin", "admin-pass"))
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty body = %q, want []", w.Body)
	}
}

func TestListTorrentsTorbox(t *testing.T) {
	e := adminSetup(t)
	e.setTarget(t, "torbox")
	admin := e.login(t, "admin", "admin-pass")
	e.tb.stats = []torrentstore.Summary{{InfoHash: "tb-hash", Name: "On TorBox", Source: "torbox", Files: []torrentstore.FileSummary{}, Viewers: []torrentstore.Viewer{}}}
	w := e.do("GET", "/api/torrents", admin)
	want := `[{"infoHash":"tb-hash","name":"On TorBox","progress":0,"size":0,"downloaded":0,"path":"","files":[],"viewers":[],"source":"torbox"}]`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if e.f.statsCalls != 0 || e.tb.calls != 1 {
		t.Fatalf("local stats calls %d, torbox stats calls %d", e.f.statsCalls, e.tb.calls)
	}

	e.tb.stats = nil
	if w := e.do("GET", "/api/torrents", admin); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("empty = %q", w.Body)
	}
	e.tb.err = httpx.Errorf(500, "TorBox is selected but no API key is configured.")
	if w := e.do("GET", "/api/torrents", admin); w.Code != 500 || w.Body.String() != "TorBox is selected but no API key is configured." {
		t.Fatalf("error = %d %q", w.Code, w.Body)
	}
}

func TestUnnecessaryTorbox(t *testing.T) {
	e := adminSetup(t)
	e.f.unnecessary = []torrentstore.Unnecessary{{InfoHash: "a", Name: "A"}}
	admin := e.login(t, "admin", "admin-pass")
	w := e.do("GET", "/api/torrents/unnecessary", admin)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"infoHash":"a"`) {
		t.Fatalf("local = %d %s", w.Code, w.Body)
	}
	e.setTarget(t, "torbox")
	w = e.do("GET", "/api/torrents/unnecessary", admin)
	if strings.TrimSpace(w.Body.String()) != "[]" || e.f.unnecCalls != 1 || e.tb.unnecCalls != 1 {
		t.Errorf("torbox = %s (calls %d, torbox %d)", w.Body, e.f.unnecCalls, e.tb.unnecCalls)
	}
	e.tb.unnecessary = []torrentstore.Unnecessary{{InfoHash: "t", Name: "T"}}
	w = e.do("GET", "/api/torrents/unnecessary", admin)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `[{"infoHash":"t","name":"T"}]` {
		t.Errorf("torbox list = %d %s", w.Code, w.Body)
	}
}

func TestDeleteUnnecessaryTorbox(t *testing.T) {
	e := adminSetup(t)
	e.setTarget(t, "torbox")
	admin := e.login(t, "admin", "admin-pass")
	w := e.do("DELETE", "/api/torrents/unnecessary", admin)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"deleted":[],"failed":[]}` {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if e.tb.delUnnec != 1 || e.f.delUnnecCall != 0 {
		t.Fatalf("torbox %d, local %d", e.tb.delUnnec, e.f.delUnnecCall)
	}
}

func TestDeleteTorrentTorbox(t *testing.T) {
	e := adminSetup(t)
	e.setTarget(t, "torbox")
	admin := e.login(t, "admin", "admin-pass")
	w := e.do("DELETE", "/api/torrents/info-hash", admin)
	if w.Code != 200 || len(e.tb.deleted) != 1 || e.tb.deleted[0] != "info-hash" || len(e.f.deleted) != 0 {
		t.Fatalf("got %d %s (%v, local %v)", w.Code, w.Body, e.tb.deleted, e.f.deleted)
	}
	e.tb.deleteErr = httpx.Errorf(404, "Torrent not found")
	if w := e.do("DELETE", "/api/torrents/info-hash", admin); w.Code != 404 || w.Body.String() != "Torrent not found" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestDeleteTorrent(t *testing.T) {
	e := adminSetup(t)
	admin := e.login(t, "admin", "admin-pass")
	w := e.do("DELETE", "/api/torrents/info-hash", admin)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"message":"Successfully deleted torrent."}` {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if len(e.f.deleted) != 1 || e.f.deleted[0] != "info-hash" {
		t.Errorf("deleted = %v", e.f.deleted)
	}
}

func TestDeleteTorrentFailure(t *testing.T) {
	e := adminSetup(t)
	e.f.deleteErr = httpx.Internal("Torrent not found", errors.New("x"))
	w := e.do("DELETE", "/api/torrents/info-hash", e.login(t, "admin", "admin-pass"))
	if w.Code != 500 || w.Body.String() != "Torrent not found" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestDeleteUnnecessaryHitsStaticRoute(t *testing.T) {
	e := adminSetup(t)
	e.f.result = torrentstore.DeleteResult{
		Deleted: []torrentstore.Unnecessary{{InfoHash: "a", Name: "A"}},
		Failed: []torrentstore.DeleteFailure{{
			Torrent: torrentstore.Unnecessary{InfoHash: "f", Name: "F"},
		}},
	}
	e.f.result.Failed[0].Error.Message = "Torrent is locked"
	w := e.do("DELETE", "/api/torrents/unnecessary", e.login(t, "admin", "admin-pass"))
	want := `{"deleted":[{"infoHash":"a","name":"A"}],"failed":[{"torrent":{"infoHash":"f","name":"F"},"error":{"message":"Torrent is locked"}}]}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if len(e.f.deleted) != 0 || e.f.delUnnecCall != 1 {
		t.Errorf("deleted=%v calls=%d", e.f.deleted, e.f.delUnnecCall)
	}
}
