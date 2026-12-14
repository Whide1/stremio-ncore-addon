package httpx

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(h HandlerFunc) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	Handle(h).ServeHTTP(rec, req)
	return rec
}

func TestHandleHTTPError(t *testing.T) {
	rec := serve(func(w http.ResponseWriter, r *http.Request) error {
		return Errorf(401, "Incorrect credentials")
	})
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if got := rec.Body.String(); got != "Incorrect credentials" {
		t.Fatalf("body = %q, want %q", got, "Incorrect credentials")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("content type = %q, want text/plain", ct)
	}
}

func TestHandleEmptyMessage(t *testing.T) {
	rec := serve(func(w http.ResponseWriter, r *http.Request) error {
		return &Error{Status: 401}
	})
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
}

func TestHandleWrappedError(t *testing.T) {
	rec := serve(func(w http.ResponseWriter, r *http.Request) error {
		return fmt.Errorf("x: %w", Errorf(404, "nope"))
	})
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := rec.Body.String(); got != "nope" {
		t.Fatalf("body = %q, want %q", got, "nope")
	}
}

func TestHandleUnknownError(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	rec := serve(func(w http.ResponseWriter, r *http.Request) error {
		return errors.New("boom")
	})
	if rec.Code != 500 {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Body.String(); got != "boom" {
		t.Fatalf("body = %q, want %q", got, "boom")
	}
}

func TestDecodeJSONMalformed(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":`))
	var dst struct {
		A string `json:"a"`
	}
	err := DecodeJSON(req, &dst)
	var he *Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if he.Status != 400 {
		t.Fatalf("status = %d, want 400", he.Status)
	}
}

func TestDecodeJSONWrongType(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}`))
	var dst struct {
		A string `json:"a"`
	}
	err := DecodeJSON(req, &dst)
	var he *Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if he.Status != 400 {
		t.Fatalf("status = %d, want 400", he.Status)
	}
}

func captureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestHandleLogsServerErrorCause(t *testing.T) {
	buf := captureLog(t)
	rec := serve(func(w http.ResponseWriter, r *http.Request) error {
		return &Error{Status: 500, Message: "Failed to do it", Cause: errors.New("secret cause")}
	})
	if rec.Code != 500 || rec.Body.String() != "Failed to do it" {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
	if !strings.Contains(buf.String(), "secret cause") || !strings.Contains(buf.String(), "Failed to do it") {
		t.Fatalf("log = %q", buf)
	}
}

func TestHandleDoesNotLogClientError(t *testing.T) {
	buf := captureLog(t)
	serve(func(w http.ResponseWriter, r *http.Request) error {
		return &Error{Status: 400, Message: "nope", Cause: errors.New("cause")}
	})
	if buf.Len() != 0 {
		t.Fatalf("unexpected log %q", buf)
	}
}
