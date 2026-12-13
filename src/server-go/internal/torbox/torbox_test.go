package torbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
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
