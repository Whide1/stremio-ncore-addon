package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

// unspecifiedAPIPaths are /api routes the spec leaves out on purpose: the
// client does not call them.
var unspecifiedAPIPaths = []string{"/api/health", "/api/config/issues", "/api/auth/"}

// contract validates requests and responses against openapi.yaml and records
// which operations answered with a 2xx.
type contract struct {
	t      *testing.T
	doc    *openapi3.T
	router routers.Router
	hits   map[string]bool
}

func newContract(t *testing.T) *contract {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.1" {
		t.Fatalf("openapi = %q, want 3.1.1", doc.OpenAPI)
	}
	if err := doc.Validate(loader.Context); err != nil {
		t.Fatalf("openapi.yaml is invalid: %v", err)
	}
	r, err := gorillamux.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	return &contract{t: t, doc: doc, router: r, hits: map[string]bool{}}
}

// validate checks one exchange: reqBody is the request body sent, rec the
// response. A request outside the spec under /api/ is an error, except
// unspecifiedAPIPaths; other paths are not checked.
func (c *contract) validate(req *http.Request, reqBody []byte, rec *httptest.ResponseRecorder) error {
	route, params, err := c.router.FindRoute(req)
	if err != nil {
		p := req.URL.Path
		if !strings.HasPrefix(p, "/api/") || slices.ContainsFunc(unspecifiedAPIPaths, func(u string) bool {
			return p == u || (strings.HasSuffix(u, "/") && strings.HasPrefix(p, u))
		}) {
			return nil
		}
		return fmt.Errorf("%s %s is not in openapi.yaml: %w", req.Method, p, err)
	}
	opts := &openapi3filter.Options{
		AuthenticationFunc:    openapi3filter.NoopAuthenticationFunc,
		IncludeResponseStatus: true,
		MultiError:            true,
	}
	vreq := req.Clone(req.Context())
	vreq.Body = io.NopCloser(bytes.NewReader(reqBody))
	in := &openapi3filter.RequestValidationInput{Request: vreq, PathParams: params, Route: route, Options: opts}
	if err := openapi3filter.ValidateRequest(req.Context(), in); err != nil {
		return fmt.Errorf("%s request: %w", route.Operation.OperationID, err)
	}
	if err := openapi3filter.ValidateResponse(req.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in,
		Status:                 rec.Code,
		Header:                 rec.Header(),
		Body:                   io.NopCloser(bytes.NewReader(rec.Body.Bytes())),
		Options:                opts,
	}); err != nil {
		return fmt.Errorf("%s response %d %q: %w", route.Operation.OperationID, rec.Code, rec.Body, err)
	}
	if rec.Code >= 200 && rec.Code < 300 {
		c.hits[route.Operation.OperationID] = true
	}
	return nil
}

// wrap returns h behind the validator: each exchange that fails validation
// fails the test.
func (c *contract) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			c.t.Fatal(err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if err := c.validate(r, body, rec); err != nil {
			c.t.Error(err)
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}

// client sends requests through a wrapped router with an optional session.
type client struct {
	t       *testing.T
	h       http.Handler
	session *http.Cookie
}

func (cl *client) do(method, path, body string) *httptest.ResponseRecorder {
	cl.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cl.session != nil {
		req.AddCookie(cl.session)
	}
	rec := httptest.NewRecorder()
	cl.h.ServeHTTP(rec, req)
	return rec
}

// expect sends a request and fails unless the status is want.
func (cl *client) expect(want int, method, path, body string) *httptest.ResponseRecorder {
	cl.t.Helper()
	rec := cl.do(method, path, body)
	if rec.Code != want {
		cl.t.Fatalf("%s %s = %d %q, want %d", method, path, rec.Code, rec.Body, want)
	}
	return rec
}

func (cl *client) login(username, password string) {
	cl.t.Helper()
	rec := cl.expect(http.StatusOK, "POST", "/api/login",
		`{"username":"`+username+`","password":"`+password+`"}`)
	for _, c := range rec.Result().Cookies() {
		if c.Name == "session" {
			cl.session = c
		}
	}
	if cl.session == nil {
		cl.t.Fatal("login set no session cookie")
	}
}

const contractSetup = `{"localIp":"10.0.0.5","remoteUrl":"","deleteAfterHitnrun":{"enabled":true,"cron":"0 3 * * *"},` +
	`"downloadTarget":"local","torboxApiKey":"",` + testCleanup + `,"admin":{"username":"root","password":"root-pass",` +
	`"preferredLanguage":"en","preferredResolutions":["1080P"]}}`

// ncoreFiles serves .torrent files by nCore id.
type ncoreFiles map[string][]byte

func (n ncoreFiles) TorrentURLByID(_ context.Context, id string) (string, error) { return id, nil }
func (n ncoreFiles) SeedRequiredInfoHashes(context.Context) ([]string, error) {
	return nil, nil
}
func (n ncoreFiles) Download(_ context.Context, url string) ([]byte, *torrentfile.Details, error) {
	d, err := torrentfile.Parse(n[url])
	return n[url], d, err
}

// contractRouter is a router on an empty database with a torrent store that
// can add the torrents in nc.
func contractRouter(t *testing.T, c *contract, nc ncoreFiles, dir string) (http.Handler, *sql.DB, *torrentstore.Store) {
	t.Helper()
	d := dbtest.Memory(t)
	store := engineStore(t, d, dir, nc)
	return c.wrap(torrentsRouter(d, store)), d, store
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %q: %v", rec.Body, err)
	}
	return v
}

// runScenario walks the client's happy path through every operation.
func runScenario(t *testing.T, c *contract) {
	dir := t.TempDir()
	fileA, hashA := buildTorrent(t, dir, "a.mkv", 32<<10)
	fileB, hashB := buildTorrent(t, dir, "b.mkv", 16<<10)
	h, d, store := contractRouter(t, c, ncoreFiles{"1": fileA, "2": fileB}, dir)
	cl := &client{t: t, h: h}

	cl.expect(http.StatusCreated, "POST", "/api/config", contractSetup)
	if got := cl.expect(http.StatusOK, "GET", "/api/config/is-configured", ""); !strings.Contains(got.Body.String(), "true") {
		t.Errorf("is-configured = %s", got.Body)
	}
	cl.login("root", "root-pass")
	me := decode[map[string]any](t, cl.expect(http.StatusOK, "GET", "/api/users/me", ""))
	if me["username"] != "root" || me["role"] != "admin" {
		t.Errorf("me = %v", me)
	}
	cfg := decode[map[string]any](t, cl.expect(http.StatusOK, "GET", "/api/config", ""))
	if cfg["remoteUrl"] != nil {
		t.Errorf("remoteUrl = %v, want null", cfg["remoteUrl"])
	}
	cfg = decode[map[string]any](t, cl.expect(http.StatusOK, "PUT", "/api/config",
		`{"localIp":"10.0.0.6","remoteUrl":"https://addon.example.com","deleteAfterHitnrun":{"enabled":false,"cron":""},`+
			`"downloadTarget":"local","torboxApiKey":"",`+testCleanup+`}`))
	if cfg["remoteUrl"] != "https://addon.example.com" {
		t.Errorf("updated config = %v", cfg)
	}

	bob := decode[map[string]any](t, cl.expect(http.StatusCreated, "POST", "/api/users",
		`{"username":"bob","password":"bob-pass","preferredLanguage":"hu","preferredResolutions":["720P","2160P"]}`))
	bobURL := "/api/users/" + strconv.Itoa(int(bob["id"].(float64)))
	if users := decode[[]any](t, cl.expect(http.StatusOK, "GET", "/api/users", "")); len(users) != 2 {
		t.Errorf("users = %v", users)
	}
	cl.expect(http.StatusOK, "PUT", bobURL, `{"username":"bobby","preferredLanguage":"en","preferredResolutions":["480P"]}`)
	cl.expect(http.StatusOK, "PUT", bobURL+"/password", `{"password":"new-pass"}`)
	cl.expect(http.StatusOK, "PUT", bobURL+"/token", "")
	cl.expect(http.StatusOK, "DELETE", bobURL, "")

	// Torrent a was just watched; b was last watched three hours ago, so
	// the cleanup may delete it.
	ctx := context.Background()
	for id, hash := range map[string]string{"1": hashA, "2": hashB} {
		if _, err := store.GetOrAdd(ctx, 1, "tt1", media.Movie, id, hash); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE users_torrents SET updated_at = updated_at - 3 * 3600 * 1000 WHERE torrent_info_hash = ?`, hashB); err != nil {
		t.Fatal(err)
	}
	if ts := decode[[]any](t, cl.expect(http.StatusOK, "GET", "/api/torrents", "")); len(ts) != 2 {
		t.Errorf("torrents = %v", ts)
	}
	un := decode[[]map[string]any](t, cl.expect(http.StatusOK, "GET", "/api/torrents/unnecessary", ""))
	if len(un) != 1 || un[0]["infoHash"] != hashB {
		t.Errorf("unnecessary = %v", un)
	}
	del := decode[map[string][]any](t, cl.expect(http.StatusOK, "DELETE", "/api/torrents/unnecessary", ""))
	if len(del["deleted"]) != 1 || len(del["failed"]) != 0 {
		t.Errorf("delete unnecessary = %v", del)
	}
	cl.expect(http.StatusOK, "DELETE", "/api/torrents/"+hashA, "")
	cl.expect(http.StatusNoContent, "POST", "/api/logout", "")
}

// runErrors sends requests the handlers reject.
func runErrors(t *testing.T, c *contract) {
	h, _, _ := contractRouter(t, c, ncoreFiles{}, t.TempDir())
	cl := &client{t: t, h: h}

	bad := strings.Replace(contractSetup, `"0 3 * * *"`, `"not a cron"`, 1)
	if rec := cl.expect(http.StatusBadRequest, "POST", "/api/config", bad); rec.Body.String() != "Invalid cron expression" {
		t.Errorf("invalid setup body = %q", rec.Body)
	}
	cl.expect(http.StatusCreated, "POST", "/api/config", contractSetup)
	if rec := cl.expect(http.StatusUnauthorized, "POST", "/api/login", `{"username":"root","password":"wrong"}`); rec.Body.String() != "Incorrect credentials" {
		t.Errorf("wrong password body = %q", rec.Body)
	}
	if rec := cl.expect(http.StatusUnauthorized, "GET", "/api/users/me", ""); rec.Body.Len() != 0 {
		t.Errorf("no session body = %q", rec.Body)
	}
	cl.login("root", "root-pass")
	rec := cl.expect(http.StatusBadRequest, "POST", "/api/users",
		`{"username":"root","password":"x","preferredLanguage":"en","preferredResolutions":["1080P"]}`)
	if got := decode[map[string]any](t, rec); got["message"] != "Username is already taken." || got["success"] != false {
		t.Errorf("duplicate username body = %s", rec.Body)
	}
}

// The admin routes ask TorBox in TorBox mode, so they fail when it does.
func TestContractTorboxFailure(t *testing.T) {
	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	h, d, _ := contractRouter(t, newContract(t), ncoreFiles{}, t.TempDir())
	cl := &client{t: t, h: h}
	cl.expect(http.StatusCreated, "POST", "/api/config", contractSetup)
	cl.login("root", "root-pass")
	for _, q := range []string{
		`UPDATE configuration SET download_target = 'torbox', torbox_api_key = 'k'`,
		`INSERT INTO torbox_torrents (info_hash, torbox_id) VALUES ('` + hash + `', 1)`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	cl.expect(http.StatusBadGateway, "GET", "/api/torrents", "")
	cl.expect(http.StatusBadGateway, "GET", "/api/torrents/unnecessary", "")
	cl.expect(http.StatusBadGateway, "DELETE", "/api/torrents/unnecessary", "")
	cl.expect(http.StatusBadGateway, "DELETE", "/api/torrents/"+hash, "")
}

func TestContractScenario(t *testing.T) {
	runScenario(t, newContract(t))
}

func TestContractErrors(t *testing.T) {
	runErrors(t, newContract(t))
}

func TestContractCoversEveryOperation(t *testing.T) {
	c := newContract(t)
	runScenario(t, c)
	runErrors(t, c)
	var ids []string
	for _, item := range c.doc.Paths.Map() {
		for _, op := range item.Operations() {
			ids = append(ids, op.OperationID)
		}
	}
	if len(ids) != 17 {
		t.Errorf("openapi.yaml has %d operations, want 17", len(ids))
	}
	for _, id := range ids {
		if !c.hits[id] {
			t.Errorf("operation %s never answered with a 2xx", id)
		}
	}
}

func TestContractRejectsExtraFields(t *testing.T) {
	c := newContract(t)
	me := `{"id":1,"username":"root","role":"admin","preferredLanguage":"en","preferredResolutions":["1080P"],"token":"t"`
	send := func(body string) error {
		req := httptest.NewRequest("GET", "/api/users/me", nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: "s"})
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteString(body)
		return c.validate(req, nil, rec)
	}
	if err := send(me + `}`); err != nil {
		t.Fatalf("valid body rejected: %v", err)
	}
	err := send(me + `,"passwordHash":"$2a$10$x"}`)
	var re *openapi3filter.ResponseError
	if !errors.As(err, &re) || !strings.Contains(err.Error(), "passwordHash") {
		t.Fatalf("extra field: err = %v, want a response error naming passwordHash", err)
	}
}

func TestContractRejectsUnspecifiedAPIRoute(t *testing.T) {
	c := newContract(t)
	rec := httptest.NewRecorder()
	rec.WriteHeader(http.StatusNotFound)
	if err := c.validate(httptest.NewRequest("GET", "/api/nope", nil), nil, rec); err == nil {
		t.Error("GET /api/nope passed validation")
	}
	for _, p := range []string{"/api/health", "/api/config/issues", "/api/auth/tok/manifest.json", "/manifest.json"} {
		if err := c.validate(httptest.NewRequest("GET", p, nil), nil, rec); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}
