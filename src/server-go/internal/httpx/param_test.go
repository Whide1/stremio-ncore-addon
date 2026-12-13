package httpx

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestDecodeURIComponent(t *testing.T) {
	tests := map[string]string{
		"tt1:2:3.json":     "tt1:2:3.json",
		"tt1%3A2%3A3.json": "tt1:2:3.json",
		"tt1%2Ejson":       "tt1.json",
		"a%20b+c":          "a b+c",
		"%C3%B6":           "ö",
		"tt1%ZZ":           "tt1%ZZ",   // malformed: whole decode fails, no valid run
		"tt1%3A%ZZ":        "tt1:%ZZ",  // valid runs still decoded
		"x%FF%3Ay":         "x%FF%3Ay", // invalid UTF-8 run kept as is
		"x%FF-%3A":         "x%FF-:",
		"%":                "%",
		"%2":               "%2",
		"%25":              "%",
	}
	for in, want := range tests {
		if got := DecodeURIComponent(in); got != want {
			t.Errorf("DecodeURIComponent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathParam(t *testing.T) {
	req := func(path, rawPath, value string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.Path, r.URL.RawPath = path, rawPath
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", value)
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
		return PathParam(r, "id")
	}
	// chi routed on RawPath: the value is still escaped.
	if got := req("/tt1:2:3", "/tt1%3A2%3A3", "tt1%3A2%3A3"); got != "tt1:2:3" {
		t.Errorf("raw path: %q", got)
	}
	// No RawPath: chi routed on the decoded Path, so do not decode twice.
	if got := req("/a%41", "", "a%41"); got != "a%41" {
		t.Errorf("decoded path: %q", got)
	}
}
