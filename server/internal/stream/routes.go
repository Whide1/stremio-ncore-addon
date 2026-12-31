package stream

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
)

// Searcher finds nCore torrents. *ncore.Client implements it.
type Searcher interface {
	// season and episode are empty for movies; the search may skip torrents
	// that clearly name another episode.
	SearchByIMDb(ctx context.Context, imdbID string, t media.Type, season, episode string) ([]*ncore.Torrent, error)
	// SearchByTitle returns speculated torrents (IsSpeculated is set).
	SearchByTitle(ctx context.Context, title string, t media.Type, season, episode string) ([]*ncore.Torrent, error)
}

// TorboxLookup reports which torrents TorBox can serve at once. *torbox.Client
// implements it. Both return lowercased hashes.
type TorboxLookup interface {
	CheckCached(ctx context.Context, key string, hashes []string) (map[string]bool, error)
	FinishedHashes(ctx context.Context, key string) (map[string]bool, error)
}

// MetaLookup finds the title of a movie or show. *Cinemeta implements it.
type MetaLookup interface {
	Name(ctx context.Context, t media.Type, imdbID string) (string, error)
}

// RequestBase returns the addon URL that the stream URLs start with: the
// remote URL when the request came in on its host, else the local URL.
func RequestBase(r *http.Request, c *config.Config) string {
	if c.RemoteURL != nil && *c.RemoteURL != "" {
		if u, err := url.Parse(*c.RemoteURL); err == nil && normHost(u.Scheme, u.Host) == normHost(u.Scheme, r.Host) {
			return *c.RemoteURL
		}
	}
	return c.LocalURL
}

// normHost lowercases host and drops the scheme's default port, like the
// host of a JS URL.
func normHost(scheme, host string) string {
	h := strings.ToLower(host)
	if (scheme == "https" && strings.HasSuffix(h, ":443")) || (scheme == "http" && strings.HasSuffix(h, ":80")) {
		h = h[:strings.LastIndexByte(h, ':')]
	}
	return h
}

var imdbIDRe = regexp.MustCompile(`tt\d+(:\d+:\d+)?(\.json)?$`)

type lister struct {
	cfg    *config.Store
	search Searcher
	torbox TorboxLookup
	meta   MetaLookup
}

// Routes registers GET /auth/{token}/stream/{type}/{imdbId}. Mount it under /api.
// tb should be an *Availability, which keeps the list fast.
func Routes(a *auth.Auth, cfg *config.Store, s Searcher, tb TorboxLookup, meta MetaLookup) func(chi.Router) {
	l := &lister{cfg: cfg, search: s, torbox: tb, meta: meta}
	return func(r chi.Router) {
		r.With(a.RequireURLToken(false), cfg.RequireConfigured(http.StatusInternalServerError)).
			Get("/auth/{token}/stream/{type}/{imdbId}", httpx.Handle(l.list))
	}
}

func (l *lister) list(w http.ResponseWriter, r *http.Request) (err error) {
	start := time.Now()
	ctx := r.Context()
	typ := media.Type(httpx.PathParam(r, "type"))
	if !typ.Valid() {
		return httpx.Errorf(http.StatusBadRequest, "Invalid type")
	}
	raw := httpx.PathParam(r, "imdbId")
	if !strings.HasPrefix(raw, "tt") || !imdbIDRe.MatchString(raw) {
		return httpx.Errorf(http.StatusBadRequest, "Invalid IMDb ID")
	}
	parts := strings.Split(strings.TrimSuffix(raw, ".json"), ":")
	imdbID, season, episode := parts[0], "", ""
	if len(parts) > 1 {
		season = parts[1]
	}
	if len(parts) > 2 {
		episode = parts[2]
	}
	u := auth.UserFrom(ctx)
	cfg := config.From(ctx)
	isTorbox := cfg.DownloadTarget == config.TargetTorbox
	target := "local"
	if isTorbox {
		target = "torbox"
	}
	ctx, span := telemetry.Start(ctx, "stream.list", telemetry.Str("media_type", string(typ)), telemetry.Str("target", target))
	defer func() {
		if err != nil {
			span.Fail()
		}
		span.End()
		telemetry.StreamList(time.Since(start), string(typ), target)
	}()

	withFile := func(ts []*ncore.Torrent) []*ncore.Torrent {
		out := make([]*ncore.Torrent, 0, len(ts))
		for _, t := range ts {
			if _, ok := t.SearchedFile(typ, season, episode); ok {
				out = append(out, t)
			}
		}
		return out
	}

	speculated := false
	found, err := l.search.SearchByIMDb(ctx, imdbID, typ, season, episode)
	if err != nil {
		return err
	}
	torrents := withFile(found)
	if len(torrents) == 0 {
		speculated = true
		mctx, mspan := telemetry.Start(ctx, "cinemeta.lookup")
		name, err := l.meta.Name(mctx, typ, imdbID)
		if err != nil {
			mspan.Fail()
		}
		mspan.End()
		if err != nil {
			slog.WarnContext(ctx, "Failed to fetch metadata from Cinemeta", "error", err)
		} else if byTitle, err := l.search.SearchByTitle(ctx, name, typ, season, episode); err != nil {
			slog.WarnContext(ctx, "Failed to fetch torrents by title", "error", err)
		} else {
			torrents = withFile(byTitle)
		}
	}

	ncoreDur := time.Since(start)

	addonURL := RequestBase(r, cfg)

	var onTorbox map[string]bool
	torboxStart := time.Now()
	if isTorbox {
		onTorbox, err = l.torboxHashes(ctx, torrents)
		if err != nil {
			return err
		}
	}
	torboxDur := time.Since(torboxStart)
	torrents = Order(torrents, u.PreferredLanguage, u.PreferredResolutions, typ, season, episode, onTorbox)

	streams := make([]Stream, len(torrents))
	for i, t := range torrents {
		idx, _ := t.SearchedFile(typ, season, episode)
		in := FromTorrentInput{
			Torrent: t, FileIndex: idx, Token: httpx.PathParam(r, "token"), AddonURL: addonURL,
			IMDbID: imdbID, Type: typ, IsRecommended: i == 0, PreferredLanguage: u.PreferredLanguage,
		}
		if isTorbox {
			cached := onTorbox[strings.ToLower(t.InfoHash)]
			in.Torbox = &cached
		}
		streams[i] = FromTorrent(in)
	}
	span.Set(telemetry.Int("streams", len(streams)), telemetry.Bool("speculated", speculated))
	slog.InfoContext(ctx, "Stream list", "total_ms", time.Since(start).Milliseconds(), "ncore_ms", ncoreDur.Milliseconds(),
		"torbox_ms", torboxDur.Milliseconds(), "streams", len(streams))
	httpx.WriteJSON(w, http.StatusOK, map[string][]Stream{"streams": streams})
	return nil
}

// torboxHashes returns the lowercased hashes TorBox has cached or the account
// has finished. Private torrents may not be in TorBox's shared cache, so the
// account is checked too. Each lookup's failure is logged; the other's result
// is still used.
func (l *lister) torboxHashes(ctx context.Context, torrents []*ncore.Torrent) (_ map[string]bool, err error) {
	ctx, span := telemetry.Start(ctx, "torbox.availability", telemetry.Int("torrents", len(torrents)))
	defer func() {
		if err != nil {
			span.Fail()
		}
		span.End()
	}()
	key, err := l.cfg.TorboxAPIKey(ctx)
	if err != nil {
		return nil, err
	}
	hashes := make([]string, len(torrents))
	for i, t := range torrents {
		hashes[i] = t.InfoHash
	}
	var cached, finished map[string]bool
	var cachedErr, finishedErr error
	var wg sync.WaitGroup
	wg.Go(func() { cached, cachedErr = l.torbox.CheckCached(ctx, key, hashes) })
	wg.Go(func() { finished, finishedErr = l.torbox.FinishedHashes(ctx, key) })
	wg.Wait()

	all := map[string]bool{}
	for _, res := range []struct {
		hashes map[string]bool
		err    error
	}{{cached, cachedErr}, {finished, finishedErr}} {
		if res.err != nil {
			slog.WarnContext(ctx, "Failed to check TorBox availability", "error", res.err)
			continue
		}
		for h := range res.hashes {
			all[h] = true
		}
	}
	return all, nil
}
