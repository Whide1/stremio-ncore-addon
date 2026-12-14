// Package web serves the built React client: the files Vite writes to dist
// (pnpm build:client), embedded in the binary, with an SPA fallback to
// index.html for client-side routes.
package web

import (
	"bytes"
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// dist always holds .gitkeep, so the binary builds before the client does.
//
//go:embed all:dist
var dist embed.FS

const (
	indexFile = "index.html"
	// assetsDir holds Vite's content-hashed files.
	assetsDir = "assets"
	// notBuilt is sent when dist has no index.html.
	notBuilt = "frontend not built: run pnpm build:client"
)

// Files returns the embedded client build, rooted at dist.
func Files() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // "dist" is a valid path
	}
	return sub
}

// Handler serves fsys for GET and HEAD (other methods get 405):
//   - an existing file is served as is; files under /assets/ are cached for
//     a year as immutable, since their names carry a content hash;
//   - a missing file under /assets/ is 404, so a stale page after an upgrade
//     does not load index.html as a script;
//   - any other path serves index.html with Cache-Control: no-cache, or 503
//     if the client was not built.
//
// Paths are cleaned and looked up inside fsys only.
func Handler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		asset := name == assetsDir || strings.HasPrefix(name, assetsDir+"/")

		if name != "" && name != indexFile {
			if content, ok := open(fsys, name); ok {
				if asset {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				http.ServeContent(w, r, name, time.Time{}, content)
				return
			}
		}
		if asset {
			http.NotFound(w, r)
			return
		}
		content, ok := open(fsys, indexFile)
		if !ok {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, notBuilt)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, indexFile, time.Time{}, content)
	})
}

// open returns the content of the regular file name in fsys, or false if
// there is none.
func open(fsys fs.FS, name string) (io.ReadSeeker, bool) {
	if !fs.ValidPath(name) {
		return nil, false
	}
	info, err := fs.Stat(fsys, name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, false
	}
	return bytes.NewReader(b), true
}
