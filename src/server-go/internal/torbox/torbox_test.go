package torbox

import (
	"context"
	"errors"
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
		{"unauthorized no body", 401, ``, false, 0},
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
	got, err := c.ValidateKey(context.Background(), "k1")
	if err != nil || !got {
		t.Fatalf("got (%v, %v), want (true, nil)", got, err)
	}
}

func TestValidateKeyErrorDoesNotLeakKey(t *testing.T) {
	const key = "super-secret-key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	t.Cleanup(srv.Close)
	_, err := (&Client{BaseURL: srv.URL}).ValidateKey(context.Background(), key)
	var he *httpx.Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v, want *httpx.Error", err)
	}
	if strings.Contains(he.Error(), key) || strings.Contains(he.Message, key) {
		t.Fatalf("error leaks key: %v", he)
	}
	if he.Cause != nil && strings.Contains(he.Cause.Error(), key) {
		t.Fatalf("cause leaks key: %v", he.Cause)
	}
}
