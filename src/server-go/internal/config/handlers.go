package config

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

// KeyValidator checks a TorBox API key.
type KeyValidator interface {
	ValidateKey(ctx context.Context, key string) (bool, error)
}

type handlers struct {
	store    *Store
	kv       KeyValidator
	onChange func(*Config)
}

// Routes returns the router setup for /config. Mount it under /api. onChange
// may be nil.
func Routes(a *auth.Auth, s *Store, kv KeyValidator, onChange func(*Config)) func(chi.Router) {
	h := &handlers{store: s, kv: kv, onChange: onChange}
	return func(r chi.Router) {
		r.Get("/config/is-configured", httpx.Handle(h.isConfigured))
		r.With(a.RequireSession(auth.AnyUser)).Get("/config", httpx.Handle(h.get))
		r.Post("/config", httpx.Handle(h.setup))
		r.With(a.RequireSession(auth.AdminOnly)).Put("/config", httpx.Handle(h.update))
	}
}

func (h *handlers) isConfigured(w http.ResponseWriter, r *http.Request) error {
	c, err := h.store.Get(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"isConfigured": c != nil})
	return nil
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) error {
	c, err := h.store.Get(r.Context())
	if err != nil {
		return err
	}
	if c == nil {
		return &httpx.Error{Status: http.StatusNotFound}
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

// checkKey validates the TorBox key when the target is torbox. key is the key
// from the request, falling back to stored.
func (h *handlers) checkKey(r *http.Request, target, key, stored string) error {
	if target != TargetTorbox {
		return nil
	}
	if key == "" {
		key = stored
	}
	if key == "" {
		return httpx.Errorf(http.StatusBadRequest, "TorBox API key is required.")
	}
	ok, err := h.kv.ValidateKey(r.Context(), key)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Errorf(http.StatusBadRequest, "Invalid TorBox API key.")
	}
	return nil
}

func (h *handlers) setup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	existing, err := h.store.Get(ctx)
	if err != nil {
		return err
	}
	if existing != nil {
		return httpx.Errorf(http.StatusBadRequest, "Config already exists.")
	}
	var req SetupRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := req.Validate(); err != nil {
		return err
	}
	u, err := h.store.Users.ByUsername(ctx, req.Admin.Username)
	if err != nil {
		return err
	}
	if u != nil {
		return httpx.Errorf(http.StatusBadRequest, "Username is already taken.")
	}
	if err := h.checkKey(r, req.DownloadTarget, req.TorboxAPIKey, ""); err != nil {
		return err
	}
	const setupFailed = "Failed to save configuration or create admin user"
	if err := h.store.Setup(ctx, req); err != nil {
		if errors.Is(err, ErrAlreadyConfigured) {
			return httpx.Errorf(http.StatusBadRequest, "Config already exists.")
		}
		return httpx.Internal(setupFailed, err)
	}
	if h.onChange != nil {
		c, err := h.store.Get(ctx)
		if err != nil {
			return httpx.Internal(setupFailed, err)
		}
		h.onChange(c)
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]string{"message": "Setup completed successfully."})
	return nil
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	existing, err := h.store.Get(ctx)
	if err != nil {
		return err
	}
	if existing == nil {
		return httpx.Errorf(http.StatusNotFound, "Addon configuration is missing.")
	}
	var req UpdateRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := req.Validate(); err != nil {
		return err
	}
	stored, err := h.store.TorboxAPIKey(ctx)
	if err != nil {
		return err
	}
	if err := h.checkKey(r, req.DownloadTarget, req.TorboxAPIKey, stored); err != nil {
		return err
	}
	c, err := h.store.Update(ctx, req)
	if err != nil {
		return httpx.Internal("Failed to update configuration", err)
	}
	if h.onChange != nil {
		h.onChange(c)
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

// NcoreChecker reports whether nCore can be reached with the configured
// credentials. *ncore.Client implements it.
type NcoreChecker interface {
	IsAccessible(ctx context.Context) bool
}

// IssuesRoute returns the router setup for GET /config/issues. Mount it under /api.
func IssuesRoute(a *auth.Auth, s *Store, kv KeyValidator, nc NcoreChecker) func(chi.Router) {
	return func(r chi.Router) {
		r.With(a.RequireSession(auth.AnyUser)).Get("/config/issues", httpx.Handle(func(w http.ResponseWriter, r *http.Request) error {
			ctx := r.Context()
			isNcoreOk := nc.IsAccessible(ctx)
			var isTorboxOk *bool
			c, err := s.Get(ctx)
			if err != nil {
				return err
			}
			if c != nil && c.DownloadTarget == TargetTorbox {
				ok := false
				key, err := s.TorboxAPIKey(ctx)
				if err != nil {
					return err
				}
				if key != "" {
					if valid, err := kv.ValidateKey(ctx, key); err == nil {
						ok = valid
					}
				}
				isTorboxOk = &ok
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"isNcoreOk": isNcoreOk, "isTorboxOk": isTorboxOk})
			return nil
		}))
	}
}
