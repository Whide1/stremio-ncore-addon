// Package static serves the public client files the server itself links to:
// the TorBox placeholder video and the addon logo. They are byte copies of
// src/client/public, embedded in the binary.
package static

import (
	"bytes"
	"embed"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	// PlaceholderFile is played while TorBox is still downloading.
	PlaceholderFile = "torbox-downloading.mp4"
	// LogoFile is the addon logo the manifest points at.
	LogoFile = "stremio-ncore-addon-logo-rounded.png"
)

//go:embed torbox-downloading.mp4 stremio-ncore-addon-logo-rounded.png
var files embed.FS

// Routes registers GET /torbox-downloading.mp4 and
// GET /stremio-ncore-addon-logo-rounded.png. Mount it at the root.
func Routes() func(chi.Router) {
	return func(r chi.Router) {
		r.Get("/"+PlaceholderFile, handler(PlaceholderFile, "video/mp4"))
		r.Get("/"+LogoFile, handler(LogoFile, "image/png"))
	}
}

func handler(name, contentType string) http.HandlerFunc {
	b, err := files.ReadFile(name)
	if err != nil {
		panic(err) // embedded above
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		// ServeContent answers Range requests (206) and HEAD.
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	}
}
