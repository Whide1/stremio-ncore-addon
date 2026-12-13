package playback

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/config"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentstore"
)

// adminStore is the part of *torrentstore.Store the admin routes use.
type adminStore interface {
	Stats(ctx context.Context) ([]torrentstore.Summary, error)
	Unnecessary(ctx context.Context) ([]torrentstore.Unnecessary, error)
	DeleteUnnecessary(ctx context.Context) (torrentstore.DeleteResult, error)
	Delete(ctx context.Context, infoHash string) error
}

// AdminRoutes registers the admin-only torrent routes. Mount it under /api.
func AdminRoutes(a *auth.Auth, cfg *config.Store, s *torrentstore.Store) func(chi.Router) {
	return adminRoutes(a, cfg, s)
}

func adminRoutes(a *auth.Auth, cfg *config.Store, s adminStore) func(chi.Router) {
	h := &admin{cfg: cfg, store: s}
	return func(r chi.Router) {
		g := r.With(a.RequireSession(auth.AdminOnly))
		g.Get("/torrents", httpx.Handle(h.list))
		g.Get("/torrents/unnecessary", httpx.Handle(h.unnecessary))
		// chi matches the static segment before {infoHash}.
		g.Delete("/torrents/unnecessary", httpx.Handle(h.deleteUnnecessary))
		g.Delete("/torrents/{infoHash}", httpx.Handle(h.delete))
	}
}

type admin struct {
	cfg   *config.Store
	store adminStore
}

func (h *admin) torbox(r *http.Request) (bool, error) {
	c, err := h.cfg.Get(r.Context())
	if err != nil {
		return false, err
	}
	return c != nil && c.DownloadTarget == config.TargetTorbox, nil
}

func (h *admin) list(w http.ResponseWriter, r *http.Request) error {
	torbox, err := h.torbox(r)
	if err != nil {
		return err
	}
	out := []torrentstore.Summary{}
	// TorBox stats are added with the TorBox store.
	if !torbox {
		stats, err := h.store.Stats(r.Context())
		if err != nil {
			return err
		}
		if stats != nil {
			out = stats
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *admin) unnecessary(w http.ResponseWriter, r *http.Request) error {
	torbox, err := h.torbox(r)
	if err != nil {
		return err
	}
	out := []torrentstore.Unnecessary{}
	// TorBox torrents live on TorBox and are not managed by the cleanup.
	if !torbox {
		u, err := h.store.Unnecessary(r.Context())
		if err != nil {
			return err
		}
		if u != nil {
			out = u
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *admin) deleteUnnecessary(w http.ResponseWriter, r *http.Request) error {
	res, err := h.store.DeleteUnnecessary(r.Context())
	if err != nil {
		return err
	}
	if res.Deleted == nil {
		res.Deleted = []torrentstore.Unnecessary{}
	}
	if res.Failed == nil {
		res.Failed = []torrentstore.DeleteFailure{}
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (h *admin) delete(w http.ResponseWriter, r *http.Request) error {
	if err := h.store.Delete(r.Context(), httpx.PathParam(r, "infoHash")); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"message": "Successfully deleted torrent."})
	return nil
}
