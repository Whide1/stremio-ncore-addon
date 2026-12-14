package httpx

import (
	"net/http"
	"net/url"
	"regexp"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

// PathParam returns the chi URL parameter decoded once, like Hono's
// c.req.param(). chi matches on r.URL.RawPath when it is set, leaving the
// parameter escaped; otherwise it matches on the already decoded r.URL.Path.
func PathParam(r *http.Request, name string) string {
	v := chi.URLParam(r, name)
	if r.URL.RawPath == "" {
		return v
	}
	return DecodeURIComponent(v)
}

var escapeRun = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+`)

// DecodeURIComponent mirrors Hono's tryDecodeURIComponent: decode the whole
// string; if that fails (malformed escape or invalid UTF-8), decode each run
// of %XX escapes on its own and keep the runs that fail as they are.
func DecodeURIComponent(s string) string {
	if d, ok := decodeComponent(s); ok {
		return d
	}
	return escapeRun.ReplaceAllStringFunc(s, func(run string) string {
		if d, ok := decodeComponent(run); ok {
			return d
		}
		return run
	})
}

// decodeComponent is JS decodeURIComponent: '+' stays, and the result must
// be valid UTF-8.
func decodeComponent(s string) (string, bool) {
	d, err := url.PathUnescape(s)
	if err != nil || !utf8.ValidString(d) {
		return "", false
	}
	return d, true
}
