package main

import (
	"context"
	"io/fs"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/config"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/manifest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/playback"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/static"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/userapi"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/web"
)

// Deps are the services the routes need.
type Deps struct {
	Auth     *auth.Auth
	Users    *user.Store
	Config   *config.Store
	Torbox   *torbox.Client
	Ncore    *ncore.Client
	Cinemeta *stream.Cinemeta
	Torrents *torrentstore.Store
	// TorboxStore plays and lists torrents in TorBox mode.
	TorboxStore *torboxstore.Store
	// OnConfigChange is called after setup and update save the config.
	OnConfigChange func(*config.Config)
	// Stopping is canceled first on shutdown; playback GETs end then. Nil
	// never cancels.
	Stopping context.Context
	// Web is the built client, served for every path no route matches.
	Web fs.FS
}

// newRouter builds the HTTP routes. Module routes (auth, user, stream, ...)
// are mounted under /api as they are ported, matching the TS server's paths.
func newRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "HEAD", "PUT", "POST", "DELETE", "PATCH"},
		AllowedHeaders: []string{"*"},
	}))
	r.Use(middleware.Recoverer)
	r.Use(middleware.GetHead)

	r.Route("/api", func(r chi.Router) {
		// Unknown /api paths stay a plain 404 rather than falling through to
		// the SPA: chi would otherwise hand them the root NotFound below.
		r.NotFound(http.NotFound)
		r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
		d.Auth.Routes(r)
		r.Route("/users", userapi.Routes(d.Auth, d.Users))
		config.Routes(d.Auth, d.Config, d.Torbox, d.OnConfigChange)(r)
		config.IssuesRoute(d.Auth, d.Config, d.Torbox, d.Ncore)(r)
		stream.Routes(d.Auth, d.Config, d.Ncore, d.Torbox, d.Cinemeta)(r)
		playback.Routes(playback.PlayDeps{
			Auth: d.Auth, Config: d.Config, Torrents: d.Torrents,
			Torbox: d.TorboxStore, TorboxClient: d.Torbox, Stopping: d.Stopping,
		})(r)
		playback.AdminRoutes(d.Auth, d.Config, d.Torrents, d.TorboxStore)(r)
	})
	manifest.Routes(d.Auth, d.Config)(r)
	static.Routes()(r)
	// The client: its files, and index.html for client-side routes.
	r.NotFound(web.Handler(d.Web).ServeHTTP)

	return r
}
