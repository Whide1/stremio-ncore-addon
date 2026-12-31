package torbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
)

func serve(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api/user/me" || r.Header.Get("Authorization") != "Bearer k1" {
			t.Errorf("unexpected request %s auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL}
}

func TestValidateKey(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
		code   int
	}{
		{"success", 200, `{"success":true}`, true, 0},
		{"401", 401, `{"success":false}`, false, 0},
		{"bad token", 200, `{"success":false,"error":"BAD_TOKEN"}`, false, 0},
		{"no auth", 400, `{"success":false,"error":"NO_AUTH"}`, false, 0},
		{"500", 500, `oops`, false, 502},
		{"other error", 200, `{"success":false,"error":"SOMETHING"}`, false, 502},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := serve(t, tt.status, tt.body).ValidateKey(context.Background(), "k1")
			if tt.code == 0 {
				if err != nil || got != tt.want {
					t.Fatalf("got (%v, %v), want (%v, nil)", got, err, tt.want)
				}
				return
			}
			var he *httpx.Error
			if !errors.As(err, &he) || he.Status != tt.code ||
				he.Message != "Could not reach TorBox to verify the API key." {
				t.Fatalf("err = %v, want 502 error", err)
			}
		})
	}
}

func TestValidateKeyNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	_, err := (&Client{BaseURL: url}).ValidateKey(context.Background(), "k1")
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 502 {
		t.Fatalf("err = %v, want 502", err)
	}
}

func TestValidateKeyTrailingSlash(t *testing.T) {
	c := serve(t, 200, `{"success":true}`)
	c.BaseURL += "/"
	ok, err := c.ValidateKey(context.Background(), "k1")
	if err != nil || !ok {
		t.Fatalf("got (%v, %v)", ok, err)
	}
}

func newSrv(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL}
}

func TestCheckCachedChunksAndLowercases(t *testing.T) {
	var calls []int
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api/torrents/checkcached" || r.URL.Query().Get("format") != "list" || r.Header.Get("Authorization") != "Bearer k1" {
			t.Errorf("bad request %s", r.URL)
		}
		hs := strings.Split(r.URL.Query().Get("hash"), ",")
		calls = append(calls, len(hs))
		_, _ = w.Write([]byte(`{"success":true,"data":[{"hash":"` + strings.ToUpper(hs[0]) + `"}]}`))
	})
	hashes := make([]string, 150)
	for i := range hashes {
		hashes[i] = fmt.Sprintf("h%03d", i)
	}
	got, err := c.CheckCached(context.Background(), "k1", hashes)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != 100 || calls[1] != 50 {
		t.Fatalf("calls = %v", calls)
	}
	if !got["h000"] || !got["h100"] || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestCheckCachedNullData(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":null}`))
	})
	got, err := c.CheckCached(context.Background(), "k1", []string{"a"})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestFinishedHashes(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api/torrents/mylist" || r.URL.RawQuery != "bypass_cache=true" {
			t.Errorf("bad request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":[{"hash":"ABC","download_finished":true},{"hash":"def","download_finished":false},{"hash":"ghi"}]}`))
	})
	got, err := c.FinishedHashes(context.Background(), "k1")
	if err != nil || len(got) != 1 || !got["abc"] {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestFinishedHashesNotFoundIsEmpty(t *testing.T) {
	for _, code := range []string{"ITEM_NOT_FOUND", "NOT_OWNER"} {
		c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"success":false,"error":"` + code + `","detail":"x"}`))
		})
		got, err := c.FinishedHashes(context.Background(), "k1")
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("%s: got %v, %v", code, got, err)
		}
	}
}

func TestTorboxFailureMessages(t *testing.T) {
	tests := []struct {
		name, body, want string
		status           int
	}{
		{"both", `{"success":false,"error":"BAD","detail":"nope"}`, "TorBox failed to list torrents: BAD: nope", 400},
		{"error only", `{"success":false,"error":"BAD"}`, "TorBox failed to list torrents: BAD", 400},
		{"detail only", `{"success":false,"detail":"nope"}`, "TorBox failed to list torrents: nope", 200},
		{"neither", `oops`, "TorBox failed to list torrents: unknown error", 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := c.FinishedHashes(context.Background(), "secretkey")
			var he *httpx.Error
			if !errors.As(err, &he) || he.Status != 502 || he.Message != tt.want {
				t.Fatalf("got %#v", err)
			}
		})
	}
}

func TestTorboxTransportFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	c := &Client{BaseURL: srv.URL}
	srv.Close()
	_, err := c.CheckCached(context.Background(), "secretkey", []string{"a"})
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 502 || he.Message != "TorBox request failed while trying to check cached torrents" {
		t.Fatalf("got %#v", err)
	}
}

func msgOf(t *testing.T, err error) string {
	t.Helper()
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 502 {
		t.Fatalf("want 502 httpx.Error, got %#v", err)
	}
	return he.Message
}

func jsonReply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestGetTorrentMapsAndSendsParams(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api/torrents/mylist" || r.URL.Query().Get("id") != "7" ||
			r.URL.Query().Get("bypass_cache") != "true" || r.Header.Get("Authorization") != "Bearer KEY" {
			t.Errorf("bad request %s auth %q", r.URL, r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"success":true,"data":{"id":7,"hash":"ABC","name":"n","download_finished":true,"progress":1,"download_state":"uploading","files":[{"id":0,"name":"n/a.mkv","short_name":"a.mkv","size":10}]}}`))
	})
	got, err := c.GetTorrent(context.Background(), "KEY", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := Torrent{ID: 7, Hash: "abc", Name: "n", DownloadFinished: true, Progress: 1, DownloadState: "uploading",
		Files: []File{{ID: 0, Name: "n/a.mkv", ShortName: "a.mkv", Size: 10}}}
	if fmt.Sprintf("%+v", *got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("got %+v want %+v", *got, want)
	}
}

func TestGetTorrentDefaults(t *testing.T) {
	c := newSrv(t, jsonReply(200, `{"success":true,"data":{"id":1,"hash":"H","name":"n","files":null}}`))
	got, err := c.GetTorrent(context.Background(), "KEY", 1)
	if err != nil || got.DownloadState != "unknown" || got.Progress != 0 || got.DownloadFinished || got.Files == nil || len(got.Files) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestGetTorrentMissing(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"item not found": jsonReply(404, `{"success":true,"error":"ITEM_NOT_FOUND","data":null}`),
		"not owner":      jsonReply(403, `{"success":false,"error":"NOT_OWNER"}`),
		"null data":      jsonReply(200, `{"success":true,"data":null}`),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := newSrv(t, h).GetTorrent(context.Background(), "KEY", 1)
			if got != nil || err != nil {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestGetTorrentErrors(t *testing.T) {
	for code, status := range map[string]int{"DATABASE_ERROR": 500, "RATE_LIMIT_EXCEEDED": 429} {
		c := newSrv(t, jsonReply(status, `{"success":false,"error":"`+code+`","data":null}`))
		_, err := c.GetTorrent(context.Background(), "KEY", 1)
		if m := msgOf(t, err); m != "TorBox failed to get torrent 1: "+code {
			t.Fatalf("msg %q", m)
		}
	}
}

func TestFindTorrentByHash(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("bypass_cache") != "true" || q.Has("id") {
			t.Errorf("bad query %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"hash":"other","name":"o","files":[]},{"id":2,"hash":"ABCDEF","name":"m","files":[]}]}`))
	})
	got, err := c.FindTorrentByHash(context.Background(), "KEY", "abcdef")
	if err != nil || got == nil || got.ID != 2 || got.Hash != "abcdef" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := c.FindTorrentByHash(context.Background(), "KEY", "zzz"); got != nil || err != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestListTorrents(t *testing.T) {
	c := newSrv(t, jsonReply(200, `{"success":true,"data":[{"id":1,"hash":"AA","name":"a"},{"id":2,"hash":"BB","name":"b"}]}`))
	got, err := c.ListTorrents(context.Background(), "KEY")
	if err != nil || len(got) != 2 || got[0].Hash != "aa" {
		t.Fatalf("got %+v, %v", got, err)
	}
	empty := newSrv(t, jsonReply(404, `{"success":true,"error":"ITEM_NOT_FOUND","data":null}`))
	got, err = empty.ListTorrents(context.Background(), "KEY")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
	bad := newSrv(t, jsonReply(500, `{"success":false,"error":"X","detail":"y"}`))
	_, err = bad.ListTorrents(context.Background(), "KEY")
	if m := msgOf(t, err); m != "TorBox failed to list torrents: X: y" {
		t.Fatalf("msg %q", m)
	}
}

func TestTorrentActiveFlag(t *testing.T) {
	c := newSrv(t, jsonReply(200, `{"success":true,"data":[{"id":1,"hash":"AA","active":true},{"id":2,"hash":"BB","active":false},{"id":3,"hash":"CC"}]}`))
	got, err := c.ListAll(context.Background(), "KEY")
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Not said means not active: a missing field must never count as freed.
	if !got[0].Active || got[1].Active || got[2].Active {
		t.Fatalf("active = %v %v %v", got[0].Active, got[1].Active, got[2].Active)
	}
}

func TestSeedLeft(t *testing.T) {
	for eta, want := range map[string]time.Duration{
		`1209600`: 14 * 24 * time.Hour,
		`1.5`:     1500 * time.Millisecond,
		`0`:       0,
		`-1`:      0,
		`null`:    0,
		`"3600"`:  0,
		`{"a":1}`: 0,
		`1e18`:    0, // more than a duration holds
		`1e999`:   0,
	} {
		c := newSrv(t, jsonReply(200, `{"success":true,"data":[{"id":1,"hash":"AA","eta":`+eta+`},{"id":2,"hash":"BB"}]}`))
		got, err := c.ListAll(context.Background(), "KEY")
		if err != nil || len(got) != 2 {
			t.Errorf("eta %s: got %+v, %v", eta, got, err)
			continue
		}
		if got[0].SeedLeft != want || got[1].SeedLeft != 0 {
			t.Errorf("eta %s: %v and %v, want %v and 0", eta, got[0].SeedLeft, got[1].SeedLeft, want)
		}
	}
}

func TestListAll(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api/torrents/mylist" || r.URL.Query().Get("bypass_cache") != "true" || r.URL.Query().Has("id") {
			t.Errorf("bad request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"hash":"AA","name":"a"}]}`))
	})
	if got, err := c.ListAll(context.Background(), "KEY"); err != nil || len(got) != 1 || got[0].Hash != "aa" {
		t.Fatalf("got %+v, %v", got, err)
	}
	for name, h := range map[string]http.HandlerFunc{
		"item not found": jsonReply(404, `{"success":true,"error":"ITEM_NOT_FOUND","data":null}`),
		"null":           jsonReply(200, `{"success":true,"data":null}`),
		"empty list":     jsonReply(200, `{"success":true,"data":[]}`),
	} {
		got, err := newSrv(t, h).ListAll(context.Background(), "KEY")
		if err != nil || len(got) != 0 {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	// Unlike ListTorrents, an odd answer is an error: read as an empty list,
	// every torrent would look gone.
	for name, h := range map[string]http.HandlerFunc{
		"object":      jsonReply(200, `{"success":true,"data":{"odd":1}}`),
		"string":      jsonReply(200, `{"success":true,"data":"x"}`),
		"bad element": jsonReply(200, `{"success":true,"data":[{"id":"x"}]}`),
		"api error":   jsonReply(500, `{"success":false,"error":"X","detail":"y"}`),
	} {
		if _, err := newSrv(t, h).ListAll(context.Background(), "KEY"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCreateTorrentMultipart(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/api/torrents/createtorrent" || r.Header.Get("Authorization") != "Bearer KEY" {
			t.Errorf("bad request %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
			return
		}
		for k, v := range map[string]string{"seed": "2", "allow_zip": "false", "name": "The.Movie"} {
			if got := r.FormValue(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Errorf("file: %v", err)
			return
		}
		b, _ := io.ReadAll(f)
		if h.Filename != "The.Movie.torrent" || string(b) != "torrent" {
			t.Errorf("file %q %q", h.Filename, b)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":{"torrent_id":5,"hash":"ABC"}}`))
	})
	got, err := c.CreateTorrent(context.Background(), "KEY", []byte("torrent"), "The.Movie")
	if err != nil || got != (Created{TorrentID: 5, Hash: "abc"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCreateTorrentQueued(t *testing.T) {
	for name, tc := range map[string]struct {
		data string
		want Created
	}{
		"queued id":            {`{"queued_id":77,"hash":"ABC"}`, Created{QueuedID: 77, Hash: "abc"}},
		"null torrent id":      {`{"torrent_id":null,"queued_id":77,"hash":"ABC"}`, Created{QueuedID: 77, Hash: "abc"}},
		"zero torrent id":      {`{"torrent_id":0,"queued_id":77,"hash":"ABC"}`, Created{QueuedID: 77, Hash: "abc"}},
		"no id at all":         {`{"hash":"ABC","auth_id":"x"}`, Created{Hash: "abc"}},
		"ids that are not ids": {`{"torrent_id":-1,"queued_id":-1,"hash":"ABC"}`, Created{Hash: "abc"}},
		"active wins":          {`{"torrent_id":5,"queued_id":77,"hash":"ABC"}`, Created{TorrentID: 5, Hash: "abc"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newSrv(t, jsonReply(200, `{"success":true,"data":`+tc.data+`}`))
			got, err := c.CreateTorrent(context.Background(), "KEY", []byte("t"), "n")
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestCreateTorrentFailures(t *testing.T) {
	c := newSrv(t, jsonReply(400, `{"success":false,"error":"ACTIVE_LIMIT","detail":"Too many active downloads."}`))
	_, err := c.CreateTorrent(context.Background(), "KEY", []byte("t"), "n")
	if m := msgOf(t, err); m != `TorBox failed to add torrent "n": ACTIVE_LIMIT: Too many active downloads.` {
		t.Fatalf("msg %q", m)
	}
	c = newSrv(t, jsonReply(200, `{"success":true,"data":null}`))
	_, err = c.CreateTorrent(context.Background(), "KEY", []byte("t"), "n")
	if m := msgOf(t, err); m != `TorBox failed to add torrent "n"` {
		t.Fatalf("msg %q", m)
	}
}

// Only TorBox's own refusal proves that nothing was added. A gateway answers
// without a code, and a 5xx can come after the work was done.
func TestRefusedItem(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		code   string
		want   bool
	}{
		"operation":        {400, "INVALID_OPERATION", true},
		"gone":             {200, "ITEM_NOT_FOUND", true},
		"not the user's":   {400, "NOT_OWNER", true},
		"rate limit":       {200, "RATE_LIMIT_EXCEEDED", false},
		"too many":         {429, "SLOW_DOWN", false},
		"key":              {200, "BAD_TOKEN", false},
		"unauthorized":     {401, "NO", false},
		"forbidden":        {403, "NO", false},
		"plan":             {400, "PLAN_RESTRICTED_FEATURE", false},
		"slots":            {400, "ACTIVE_LIMIT", false},
		"TorBox's trouble": {200, "DATABASE_ERROR", false},
		"unknown":          {200, "UNKNOWN_ERROR", false},
		"not clear":        {500, "INVALID_OPERATION", false},
		"a gateway":        {400, "", false},
	} {
		c := newSrv(t, jsonReply(tc.status, `{"success":false,"error":"`+tc.code+`","detail":"no"}`))
		err := c.StopSeeding(context.Background(), "KEY", 7)
		if got := RefusedItem(err); err == nil || got != tc.want {
			t.Errorf("%s: RefusedItem(%v) = %v, want %v", name, err, got, tc.want)
		}
	}
	if RefusedItem(nil) {
		t.Error("no error is a refusal")
	}
}

func TestRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		refused bool
	}{
		"refusal":           {400, `{"success":false,"error":"ACTIVE_LIMIT","detail":"no"}`, true},
		"refusal in a 200":  {200, `{"success":false,"error":"DIFF_ISSUE","detail":"no"}`, true},
		"server error":      {500, `{"success":false,"error":"DATABASE_ERROR","detail":"no"}`, false},
		"error in a 200":    {200, `{"success":false,"error":"DATABASE_ERROR","detail":"no"}`, false},
		"unknown error":     {400, `{"success":false,"error":"UNKNOWN_ERROR","detail":"no"}`, false},
		"gateway page":      {504, `<html>gateway time-out</html>`, false},
		"refusal, no code":  {403, `<html>forbidden</html>`, false},
		"page in a 200":     {200, `<html>welcome</html>`, false},
		"accepted, no data": {200, `{"success":true,"data":null}`, false},
	} {
		_, err := newSrv(t, jsonReply(tc.status, tc.body)).CreateTorrent(context.Background(), "KEY", []byte("t"), "n")
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		if got := Refused(err); got != tc.refused {
			t.Errorf("%s: Refused = %v, want %v", name, got, tc.refused)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	dead := &Client{BaseURL: srv.URL}
	srv.Close()
	if _, err := dead.CreateTorrent(context.Background(), "KEY", []byte("t"), "n"); err == nil || Refused(err) {
		t.Errorf("no answer: err = %v, refused %v", err, Refused(err))
	}
}

func TestIsDuplicate(t *testing.T) {
	for name, tc := range map[string]struct {
		code, detail string
		want         bool
	}{
		"queued already": {"DIFF_ISSUE", "Download already queued.", true},
		"active already": {"DUPLICATE_ITEM", "You have this.", true},
		"exists":         {"DIFF_ISSUE", "This torrent already exists.", true},
		"queue is full":  {"DIFF_ISSUE", "You have reached the maximum queued downloads limit of 1000.", false},
		"slots are full": {"ACTIVE_LIMIT", "no", false},
	} {
		_, err := newSrv(t, jsonReply(400, `{"success":false,"error":"`+tc.code+`","detail":"`+tc.detail+`"}`)).
			CreateTorrent(context.Background(), "KEY", []byte("t"), "We.Exist.Duplicate")
		if err == nil || IsDuplicate(err) != tc.want {
			t.Errorf("%s: err = %v, IsDuplicate %v, want %v", name, err, IsDuplicate(err), tc.want)
		}
	}
}

func TestListAllReadsTheTimes(t *testing.T) {
	created := time.Date(2026, 3, 8, 21, 21, 28, 0, time.UTC)
	for name, tc := range map[string]struct {
		fields     string
		at         time.Time
		unreadable bool
	}{
		"created only":       {`"created_at":"2026-03-08T21:21:28Z","cached_at":null`, created, false},
		"cached later":       {`"created_at":"2026-03-08T21:21:28Z","cached_at":"2026-04-07T21:21:41.5+00:00"`, time.Date(2026, 4, 7, 21, 21, 41, 5e8, time.UTC), false},
		"cached earlier":     {`"created_at":"2026-03-08T21:21:28","cached_at":"2026-03-01T10:00:00Z"`, created, false},
		"neither":            {`"x":1`, time.Time{}, false},
		"created unreadable": {`"created_at":"soon"`, time.Time{}, true},
		"cached unreadable":  {`"created_at":"2026-03-08T21:21:28Z","cached_at":5`, created, true},
		"empty":              {`"created_at":""`, time.Time{}, true},
	} {
		got, err := newSrv(t, jsonReply(200, `{"success":true,"data":[{"id":1,"hash":"A",`+tc.fields+`}]}`)).ListAll(context.Background(), "KEY")
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: got %+v, %v", name, got, err)
		}
		wantCreated := time.Time{}
		if strings.Contains(tc.fields, "created_at\":\"2026") {
			wantCreated = created
		}
		if !got[0].CreatedAt.Equal(wantCreated) {
			t.Errorf("%s: created %v, want %v", name, got[0].CreatedAt, wantCreated)
		}
		if !got[0].AddedAt.Equal(tc.at) || got[0].AddedUnreadable != tc.unreadable {
			t.Errorf("%s: got %v, unreadable %v", name, got[0].AddedAt, got[0].AddedUnreadable)
		}
	}
}

func TestListQueued(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/api/queued/getqueued" || r.URL.RawQuery != "bypass_cache=true&type=torrent" ||
			r.Header.Get("Authorization") != "Bearer KEY" {
			t.Errorf("bad request %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":[` +
			`{"id":7,"hash":"ABC","name":"a","created_at":"2026-12-30T10:00:00Z","type":"torrent"},` +
			`{"id":8,"hash":"def","name":"b","created_at":"2026-12-30T10:00:00.5"},` +
			`{"id":9,"hash":"ghi","name":"c","created_at":null},` +
			`{"id":0,"hash":"jkl","name":"no id"}]}`))
	})
	got, err := c.ListQueued(context.Background(), "KEY")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	want := []Queued{
		{ID: 7, Hash: "abc", Name: "a", CreatedAt: at},
		{ID: 8, Hash: "def", Name: "b", CreatedAt: at.Add(500 * time.Millisecond)},
		{ID: 9, Hash: "ghi", Name: "c"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i].ID != want[i].ID || got[i].Hash != want[i].Hash || got[i].Name != want[i].Name || !got[i].CreatedAt.Equal(want[i].CreatedAt) {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestListQueuedEmptyAndErrors(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"empty":     jsonReply(200, `{"success":true,"data":[]}`),
		"null":      jsonReply(200, `{"success":true,"data":null}`),
		"not found": jsonReply(404, `{"success":false,"error":"ITEM_NOT_FOUND"}`),
	} {
		if got, err := newSrv(t, h).ListQueued(context.Background(), "KEY"); err != nil || len(got) != 0 {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	_, err := newSrv(t, jsonReply(500, `{"success":false,"error":"X","detail":"y"}`)).ListQueued(context.Background(), "KEY")
	if m := msgOf(t, err); m != "TorBox failed to list queued torrents: X: y" {
		t.Errorf("msg %q", m)
	}
	// Not "empty": the caller would take the torrent for missing.
	_, err = newSrv(t, jsonReply(200, `{"success":true,"data":{"odd":1}}`)).ListQueued(context.Background(), "KEY")
	if m := msgOf(t, err); m != "TorBox failed to list queued torrents" {
		t.Errorf("msg %q", m)
	}
}

// controls are the calls that change the account.
var controls = map[string]struct {
	call               func(c *Client, id int64) error
	path, body, action string
}{
	"start queued": {
		func(c *Client, id int64) error {
			return c.ControlQueued(context.Background(), "SECRETKEY", id, QueueStart)
		},
		"/v1/api/queued/controlqueued", `{"queued_id":7,"operation":"start"}`, "start queued torrent 7",
	},
	"delete queued": {
		func(c *Client, id int64) error {
			return c.ControlQueued(context.Background(), "SECRETKEY", id, QueueDelete)
		},
		"/v1/api/queued/controlqueued", `{"queued_id":7,"operation":"delete"}`, "delete queued torrent 7",
	},
	"stop seeding": {
		func(c *Client, id int64) error { return c.StopSeeding(context.Background(), "SECRETKEY", id) },
		"/v1/api/torrents/controltorrent", `{"torrent_id":7,"operation":"stop_seeding"}`, "stop seeding torrent 7",
	},
	"resume": {
		func(c *Client, id int64) error { return c.ResumeTorrent(context.Background(), "SECRETKEY", id) },
		"/v1/api/torrents/controltorrent", `{"torrent_id":7,"operation":"resume"}`, "resume torrent 7",
	},
	"delete torrent": {
		func(c *Client, id int64) error { return c.DeleteTorrent(context.Background(), "SECRETKEY", id) },
		"/v1/api/torrents/controltorrent", `{"torrent_id":7,"operation":"delete"}`, "delete torrent 7",
	},
}

func TestControls(t *testing.T) {
	for name, tc := range controls {
		t.Run(name, func(t *testing.T) {
			var calls int
			c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				b, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != tc.path || r.URL.RawQuery != "" || string(b) != tc.body ||
					r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer SECRETKEY" {
					t.Errorf("bad request %s %s %q", r.Method, r.URL, b)
				}
				_, _ = w.Write([]byte(`{"success":true,"detail":"ok","data":null}`))
			})
			if err := tc.call(c, 7); err != nil || calls != 1 {
				t.Fatalf("err %v, %d calls", err, calls)
			}

			c = newSrv(t, jsonReply(400, `{"success":false,"error":"X","detail":"y"}`))
			err := tc.call(c, 7)
			if m := msgOf(t, err); m != "TorBox failed to "+tc.action+": X: y" {
				t.Fatalf("msg %q", m)
			}

			srv := httptest.NewServer(http.NotFoundHandler())
			dead := &Client{BaseURL: srv.URL}
			srv.Close()
			err = tc.call(dead, 7)
			if m := msgOf(t, err); m != "TorBox request failed while trying to "+tc.action || strings.Contains(fmt.Sprintf("%+v", err), "SECRETKEY") {
				t.Fatalf("msg %q", m)
			}
		})
	}
}

// A 0 is an id the addon does not know: it must never reach TorBox.
func TestControlsRefuseBadInput(t *testing.T) {
	c := newSrv(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("request sent: %s", r.URL) })
	for name, tc := range controls {
		for _, id := range []int64{0, -1} {
			if tc.call(c, id) == nil {
				t.Errorf("%s accepted id %d", name, id)
			}
		}
	}
	if c.ControlQueued(context.Background(), "KEY", 7, QueueOp("pause")) == nil {
		t.Error("an unknown operation was accepted")
	}
}

func TestDownloadLink(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/v1/api/torrents/requestdl" || q.Get("token") != "KEY" || q.Get("torrent_id") != "5" ||
			q.Get("file_id") != "3" || q.Get("user_ip") != "1.2.3.4" {
			t.Errorf("bad request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":"https://cdn.torbox.app/file"}`))
	})
	link, err := c.DownloadLink(context.Background(), "KEY", 5, 3, "1.2.3.4")
	if err != nil || link != "https://cdn.torbox.app/file" {
		t.Fatalf("got %q, %v", link, err)
	}
}

func TestDownloadLinkOmitsEmptyUserIP(t *testing.T) {
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("user_ip") {
			t.Errorf("user_ip sent: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"success":true,"data":"https://cdn/x"}`))
	})
	if _, err := c.DownloadLink(context.Background(), "KEY", 5, 3, ""); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadLinkErrorsNeverContainKey(t *testing.T) {
	const key = "SECRETKEY"
	c := newSrv(t, jsonReply(404, `{"success":false,"error":"NOT_FOUND","detail":"nope"}`))
	_, err := c.DownloadLink(context.Background(), key, 5, 3, "")
	if m := msgOf(t, err); m != "TorBox failed to create a download link: NOT_FOUND: nope" || strings.Contains(err.Error(), key) {
		t.Fatalf("msg %q err %q", m, err)
	}
	empty := newSrv(t, jsonReply(200, `{"success":true,"data":null}`))
	_, err = empty.DownloadLink(context.Background(), key, 5, 3, "")
	if m := msgOf(t, err); m != "TorBox failed to create a download link" || strings.Contains(err.Error(), key) {
		t.Fatalf("msg %q err %q", m, err)
	}
	// Transport failure: the URL (with the key) must not surface.
	srv := httptest.NewServer(http.NotFoundHandler())
	dead := &Client{BaseURL: srv.URL}
	srv.Close()
	_, err = dead.DownloadLink(context.Background(), key, 5, 3, "")
	if m := msgOf(t, err); m != "TorBox request failed while trying to create a download link" ||
		strings.Contains(err.Error(), key) || strings.Contains(fmt.Sprint(errors.Unwrap(err)), key) {
		t.Fatalf("msg %q err %q", m, err)
	}
}

func TestMalformedRedirectNeverLeaksKey(t *testing.T) {
	const key = "SECRETKEY"
	// Go's client puts the whole Location into the error for a bad one; the
	// server echoes the query, which holds the key.
	c := newSrv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://%zz/"+r.URL.RawQuery)
		w.WriteHeader(http.StatusFound)
	})
	_, err := c.DownloadLink(context.Background(), key, 5, 3, "")
	if err == nil {
		t.Fatal("want error")
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), key) {
			t.Fatalf("error leaks the key: %q", e)
		}
	}
	if strings.Contains(fmt.Sprintf("%+v %#v", err, err), key) {
		t.Fatalf("error leaks the key: %+v", err)
	}
}
