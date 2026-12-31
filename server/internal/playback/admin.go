package playback

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

// adminStore is the part of *torrentstore.Store the admin routes use.
type adminStore interface {
	Stats(ctx context.Context) ([]torrentstore.Summary, error)
	Unnecessary(ctx context.Context) ([]torrentstore.Unnecessary, error)
	DeleteUnnecessary(ctx context.Context) (torrentstore.DeleteResult, error)
	Delete(ctx context.Context, infoHash string) error
}

// AdminRoutes registers the admin-only torrent routes. Mount it under /api.
// In TorBox mode they act on tb's torrents instead of the local ones.
func AdminRoutes(a *auth.Auth, cfg *config.Store, s *torrentstore.Store, tb TorboxAdmin) func(chi.Router) {
	return adminRoutes(a, cfg, s, tb)
}

func adminRoutes(a *auth.Auth, cfg *config.Store, s adminStore, tb TorboxAdmin) func(chi.Router) {
	h := &admin{cfg: cfg, store: s, tb: tb}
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
	tb    TorboxAdmin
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
	stats := h.store.Stats
	if torbox {
		stats = h.tb.Stats
	}
	out, err := stats(r.Context())
	if err != nil {
		return err
	}
	if out == nil {
		out = []torrentstore.Summary{}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *admin) unnecessary(w http.ResponseWriter, r *http.Request) error {
	torbox, err := h.torbox(r)
	if err != nil {
		return err
	}
	list := h.store.Unnecessary
	if torbox {
		list = h.tb.Unnecessary
	}
	out := []torrentstore.Unnecessary{}
	u, err := list(r.Context())
	if err != nil {
		return err
	}
	if u != nil {
		out = u
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *admin) deleteUnnecessary(w http.ResponseWriter, r *http.Request) error {
	torbox, err := h.torbox(r)
	if err != nil {
		return err
	}
	del := h.store.DeleteUnnecessary
	if torbox {
		del = h.tb.DeleteUnnecessary
	}
	res, err := del(r.Context())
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
	torbox, err := h.torbox(r)
	if err != nil {
		return err
	}
	del := h.store.Delete
	if torbox {
		del = h.tb.Delete
	}
	if err := del(r.Context(), httpx.PathParam(r, "infoHash")); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"message": "Successfully deleted torrent."})
	return nil
}
