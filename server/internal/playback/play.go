// Package playback serves the play route: local torrents streamed with HTTP
// range requests, or redirects to TorBox.
package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentengine"
)

// TorrentSource finds the torrents to play. *torrentstore.Store implements it.
type TorrentSource interface {
	// GetOrAdd returns the torrent, adding it to the engine once if needed,
	// and records that userID viewed it.
	GetOrAdd(ctx context.Context, userID int64, imdbID string, t media.Type, sourceID, infoHash string) (*torrentengine.Torrent, error)
	// FileSizes maps the torrent's file paths to their sizes without adding it.
	FileSizes(ctx context.Context, infoHash, sourceID string) (map[string]int64, error)
	// RecordView records that userID watched the torrent (TorBox mode).
	RecordView(ctx context.Context, userID int64, infoHash string) error
}

// PlayDeps are the play route's dependencies.
type PlayDeps struct {
	Auth     *auth.Auth
	Config   *config.Store
	Torrents TorrentSource
	// Torbox and TorboxClient serve the download target "torbox".
	Torbox       TorboxPlayer
	TorboxClient *torbox.Client
	// OnQueued, when set, is told the info hash of a torrent the user wants to
	// play but that waits in TorBox's queue, and when the user asked for it. It
	// is called again for every such request, on the request's goroutine or on
	// one of Finisher's, so it must return at once.
	OnQueued func(infoHash string, requested time.Time)
	// OnUnfinished, when set, is told the info hash of a torrent somebody wants
	// to play but that TorBox has not finished. It must return at once.
	OnUnfinished func(infoHash string)
	// Finisher finishes canceled clicks. Whoever passes one stops it; without
	// one, such work ends with the process.
	Finisher *Finisher
	// Stopping is canceled when the server shuts down: GET requests (streams
	// and the adds or TorBox uploads they wait for) end then, so the HTTP
	// servers can drain. Nil never cancels.
	Stopping context.Context
}

type player struct {
	deps  PlayDeps
	guard *clickGuard
	// open returns a reader of f bound to ctx. Tests wrap it.
	open func(ctx context.Context, f torrentengine.File) io.ReadSeekCloser
}

func newPlayer(d PlayDeps) *player {
	if d.Finisher == nil {
		d.Finisher = NewFinisher()
	}
	return &player{deps: d, guard: newClickGuard(), open: func(ctx context.Context, f torrentengine.File) io.ReadSeekCloser {
		return f.NewReader(ctx)
	}}
}

// Routes registers GET and HEAD /auth/{token}/stream. Mount it under /api.
func Routes(d PlayDeps) func(chi.Router) { return newPlayer(d).routes }

func (p *player) routes(r chi.Router) {
	// TS order: useIsConfigured, then useUrlTokenAuth.
	g := r.With(p.deps.Config.RequireConfigured(http.StatusInternalServerError), p.deps.Auth.RequireURLToken(false))
	g.Get("/auth/{token}/stream", httpx.Handle(p.get))
	g.Head("/auth/{token}/stream", httpx.Handle(p.head))
}

// playQuery is playStreamParamsSchema.
type playQuery struct {
	typ                          media.Type
	imdbID                       string
	sourceID, infoHash, filePath string
}

var imdbIDRe = regexp.MustCompile(`tt\d+(:\d+:\d+)?(\.json)?$`)

func parseQuery(r *http.Request) (playQuery, error) {
	v := r.URL.Query()
	q := playQuery{
		typ:      media.Type(v.Get("type")),
		sourceID: v.Get("torrentSourceId"),
		infoHash: v.Get("infoHash"),
		filePath: v.Get("filePath"),
	}
	if !q.typ.Valid() {
		return q, httpx.Errorf(http.StatusBadRequest, "Invalid type")
	}
	raw := v.Get("imdbId")
	if !strings.HasPrefix(raw, "tt") || !imdbIDRe.MatchString(raw) {
		return q, httpx.Errorf(http.StatusBadRequest, "Invalid IMDb ID")
	}
	q.imdbID = strings.TrimSuffix(raw, ".json")
	for _, f := range []struct{ name, val string }{
		{"torrentSourceId", q.sourceID}, {"infoHash", q.infoHash}, {"filePath", q.filePath},
	} {
		if f.val == "" {
			return q, httpx.Errorf(http.StatusBadRequest, "Invalid %s", f.name)
		}
	}
	return q, nil
}

func fileNotFound(infoHash, torrentName, filePath string) error {
	return httpx.Errorf(http.StatusNotFound, `Could not find requested file "%s" in torrent "%s" (%s)`, filePath, torrentName, infoHash)
}

// workContext is the request's context, also canceled once Stopping is: a
// GET can wait for peers or for an add far longer than a shutdown can.
func (p *player) workContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	if p.deps.Stopping == nil {
		return ctx, cancel
	}
	unregister := context.AfterFunc(p.deps.Stopping, cancel)
	return ctx, func() {
		unregister()
		cancel()
	}
}

// head answers with the file's size and type without adding the torrent. Like
// TS, it does not branch on the download target: nothing is sent to TorBox.
func (p *player) head(w http.ResponseWriter, r *http.Request) error {
	q, err := parseQuery(r)
	if err != nil {
		return err
	}
	sizes, err := p.deps.Torrents.FileSizes(r.Context(), q.infoHash, q.sourceID)
	if err != nil {
		return err
	}
	size := sizes[q.filePath]
	if size == 0 { // TS: if (!fileSize)
		return fileNotFound(q.infoHash, "unknown", q.filePath)
	}
	h := w.Header()
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Type", ContentType(q.filePath))
	w.WriteHeader(http.StatusOK)
	return nil
}

// get streams the requested byte range of a local torrent's file, always as
// a 206, or plays it through TorBox when that is the download target.
func (p *player) get(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := p.workContext(r)
	defer cancel()
	q, err := parseQuery(r)
	if err != nil {
		return err
	}
	if c := config.From(ctx); c != nil && c.DownloadTarget == config.TargetTorbox {
		return p.getTorbox(ctx, w, r, q)
	}
	// The span ends once the torrent and file are ready, not when streaming
	// does, which can take hours.
	openStart := time.Now()
	octx, span := telemetry.Start(ctx, "local.open")
	tor, err := p.deps.Torrents.GetOrAdd(octx, auth.UserFrom(ctx).ID, q.imdbID, q.typ, q.sourceID, q.infoHash)
	var file torrentengine.File
	found := false
	if err == nil {
		for _, f := range tor.Files() {
			if f.Path() == q.filePath {
				file, found = f, true
				break
			}
		}
	}
	if err != nil || !found {
		span.Fail()
	}
	span.End()
	telemetry.Play(time.Since(openStart), "local")
	if err != nil {
		return err
	}
	if !found {
		return fileNotFound(q.infoHash, tor.Name(), q.filePath)
	}
	size := file.Length()
	start, end, err := ParseRange(r.Header.Get("Range"), size)
	if err != nil {
		if re, ok := errors.AsType[*RangeError](err); ok {
			w.Header().Set("Content-Range", re.ContentRange())
		}
		return err
	}
	if start < 0 || start > end || end >= size {
		// ParseRange never returns this; a bad position must not reach
		// the engine's Seek.
		re := rangeError("Unsatisfiable range header", size)
		w.Header().Set("Content-Range", re.ContentRange())
		return re
	}

	// Reads fail once ctx ends (client gone, or shutdown), so the copy below
	// returns and the reader is closed; the torrent keeps seeding.
	rd := p.open(ctx, file)
	defer rd.Close()
	if _, err := rd.Seek(start, io.SeekStart); err != nil {
		return fmt.Errorf("seeking %q to %d: %w", q.filePath, start, err)
	}
	n := end - start + 1
	h := w.Header()
	h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	h.Set("Content-Length", strconv.FormatInt(n, 10))
	h.Set("Content-Type", ContentType(file.Path()))
	h.Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusPartialContent)
	// Send the headers now: the first bytes may wait for peers.
	_ = http.NewResponseController(w).Flush()

	if _, err := io.CopyN(w, rd, n); err != nil {
		// The status is sent, so the error can only be logged; the short
		// body makes the server drop the connection.
		if p.deps.Stopping != nil && p.deps.Stopping.Err() != nil {
			slog.Debug("Stream ended by shutdown", "infoHash", tor.InfoHash(), "file", q.filePath)
		} else if ctx.Err() != nil {
			slog.Debug("Stream client went away", "infoHash", tor.InfoHash(), "file", q.filePath)
		} else {
			slog.Warn("Streaming failed", "infoHash", tor.InfoHash(), "file", q.filePath, "error", err)
		}
	}
	return nil
}
