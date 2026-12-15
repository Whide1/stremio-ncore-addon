package web

import (
	"io"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

// Static serves the built web UI from dir (the Vite build). Content-hashed
// files under /assets/ are cached for a year, and a missing one is a plain 404
// so a stale page after an upgrade never loads index.html as a script. Any
// other path that is not a file gets index.html (the client-side router).
// Only GET and HEAD are answered; other methods get 405.
func Static(dir string) http.Handler {
	root := http.Dir(dir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			plain(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		name := path.Clean("/" + r.URL.Path)
		if strings.HasPrefix(name, "/assets/") {
			if !serveFile(w, r, root, name, "public, max-age=31536000, immutable") {
				plain(w, "404 page not found", http.StatusNotFound)
			}
			return
		}
		if name != "/" && serveFile(w, r, root, name, "no-cache") {
			return
		}
		if !serveFile(w, r, root, "/index.html", "no-cache") {
			plain(w, "web UI not built: index.html not found in WEB_DIR", http.StatusServiceUnavailable)
		}
	})
}

// serveFile serves name when it is a regular file under root.
func serveFile(w http.ResponseWriter, r *http.Request, root http.FileSystem, name, cacheControl string) bool {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	w.Header().Set("Cache-Control", cacheControl)
	http.ServeContent(w, r, info.Name(), info.ModTime(), f.(io.ReadSeeker))
	return true
}
