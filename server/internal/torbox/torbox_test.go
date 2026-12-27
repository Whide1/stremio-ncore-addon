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
		if r.URL.Path != "/v1/api/torrents/mylist" || r.URL.RawQuery != "" {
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
	id, hash, err := c.CreateTorrent(context.Background(), "KEY", []byte("torrent"), "The.Movie")
	if err != nil || id != 5 || hash != "abc" {
		t.Fatalf("got %d %q %v", id, hash, err)
	}
}

func TestCreateTorrentFailures(t *testing.T) {
	c := newSrv(t, jsonReply(400, `{"success":false,"error":"ACTIVE_LIMIT","detail":"Too many active downloads."}`))
	_, _, err := c.CreateTorrent(context.Background(), "KEY", []byte("t"), "n")
	if m := msgOf(t, err); m != `TorBox failed to add torrent "n": ACTIVE_LIMIT: Too many active downloads.` {
		t.Fatalf("msg %q", m)
	}
	c = newSrv(t, jsonReply(200, `{"success":true,"data":null}`))
	_, _, err = c.CreateTorrent(context.Background(), "KEY", []byte("t"), "n")
	if m := msgOf(t, err); m != `TorBox failed to add torrent "n"` {
		t.Fatalf("msg %q", m)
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
