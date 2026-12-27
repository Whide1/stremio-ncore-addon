// Package manifest serves the Stremio addon manifest.
package manifest

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

// Version is the addon version. Keep it equal to the version in
// client/package.json; a test checks it.
const Version = "0.10.0"

type behaviorHints struct {
	Adult                 bool `json:"adult"`
	Configurable          bool `json:"configurable"`
	ConfigurationRequired bool `json:"configurationRequired"`
}

// Manifest is the Stremio addon manifest. Field order matches the TS server.
type Manifest struct {
	ID            string        `json:"id"`
	BehaviorHints behaviorHints `json:"behaviorHints"`
	BaseURL       string        `json:"baseUrl"`
	Version       string        `json:"version"`
	Name          string        `json:"name"`
	Description   string        `json:"description"`
	Catalogs      []string      `json:"catalogs"`
	Resources     []string      `json:"resources"`
	Types         []string      `json:"types"`
	IDPrefixes    []string      `json:"idPrefixes"`
	Logo          string        `json:"logo"`
}

// New builds the manifest for addonURL. u is nil for the generic manifest.
func New(addonURL string, u *user.User) Manifest {
	desc := "Provides streams from a personal nCore account."
	if u != nil {
		desc += "\nLogged in as " + u.Username + "."
	}
	return Manifest{
		ID:            "detarkende/stremio-ncore-addon",
		BehaviorHints: behaviorHints{Configurable: u == nil, ConfigurationRequired: u == nil},
		BaseURL:       addonURL,
		Version:       Version,
		Name:          "nCore",
		Description:   desc,
		Catalogs:      []string{},
		Resources:     []string{"stream"},
		Types:         []string{"movie", "series"},
		IDPrefixes:    []string{"tt"},
		Logo:          addonURL + "/stremio-ncore-addon-logo-rounded.png",
	}
}

// Routes registers GET /manifest.json and GET /api/auth/{token}/manifest.json.
// Mount it at the root.
func Routes(a *auth.Auth, cfg *config.Store) func(chi.Router) {
	return func(r chi.Router) {
		r.Get("/manifest.json", httpx.Handle(func(w http.ResponseWriter, r *http.Request) error {
			c, err := cfg.Get(r.Context())
			if err != nil {
				return err
			}
			if c == nil {
				return httpx.Errorf(http.StatusInternalServerError, "Server configuration missing")
			}
			httpx.WriteJSON(w, http.StatusOK, New(stream.RequestBase(r, c), nil))
			return nil
		}))
		r.With(cfg.RequireConfigured(http.StatusInternalServerError), a.RequireURLToken(false)).
			Get("/api/auth/{token}/manifest.json", httpx.Handle(func(w http.ResponseWriter, r *http.Request) error {
				ctx := r.Context()
				httpx.WriteJSON(w, http.StatusOK, New(stream.RequestBase(r, config.From(ctx)), auth.UserFrom(ctx)))
				return nil
			}))
	}
}
