package main

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/manifest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/playback"
	"github.com/Whide1/stremio-ncore-addon/server/internal/static"
	"github.com/Whide1/stremio-ncore-addon/server/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
	"github.com/Whide1/stremio-ncore-addon/server/internal/userapi"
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
	// OnQueued is called when a play finds its TorBox torrent in the queue.
	OnQueued func(infoHash string, requested time.Time)
	// Finisher finishes canceled TorBox plays; see playback.PlayDeps.
	Finisher *playback.Finisher
	// OnConfigChange is called after setup and update save the config.
	OnConfigChange func(*config.Config)
	// Stopping is canceled first on shutdown; playback GETs end then. Nil
	// never cancels.
	Stopping context.Context
	// Web answers every path no route matches (the client proxy).
	Web http.Handler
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
		availability := stream.NewAvailability(d.Torbox)
		stream.Routes(d.Auth, d.Config, d.Ncore, availability, d.Cinemeta)(r)
		playback.Routes(playback.PlayDeps{
			Auth: d.Auth, Config: d.Config, Torrents: d.Torrents,
			Torbox: d.TorboxStore, TorboxClient: d.Torbox, Stopping: d.Stopping, OnQueued: d.OnQueued, Finisher: d.Finisher,
			OnUnfinished: availability.Unfinished,
		})(r)
		playback.AdminRoutes(d.Auth, d.Config, d.Torrents, d.TorboxStore)(r)
	})
	manifest.Routes(d.Auth, d.Config)(r)
	static.Routes()(r)
	// Everything else belongs to the web UI.
	r.NotFound(d.Web.ServeHTTP)

	return r
}
