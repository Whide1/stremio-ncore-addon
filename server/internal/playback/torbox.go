package playback

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/static"
	"github.com/Whide1/stremio-ncore-addon/server/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

// TorboxPlayer gets torrents onto TorBox. *torboxstore.Store implements it.
type TorboxPlayer interface {
	// Ensure returns where the torrent is on TorBox. With allowUpload, one that
	// is missing is first uploaded from nCore.
	Ensure(ctx context.Context, infoHash, sourceID string, allowUpload bool) (torboxstore.Result, error)
	// APIKey returns the TorBox key; it must never be logged or returned.
	APIKey(ctx context.Context) (string, error)
	// SetLastVideo records the video (IMDb id, with :season:episode for a
	// series) last played from the torrent.
	SetLastVideo(ctx context.Context, infoHash, videoID string) error
}

// TorboxAdmin is what the admin routes do with the TorBox torrents.
// *torboxstore.Store implements it.
type TorboxAdmin interface {
	Stats(ctx context.Context) ([]torrentstore.Summary, error)
	Unnecessary(ctx context.Context) ([]torrentstore.Unnecessary, error)
	DeleteUnnecessary(ctx context.Context) (torrentstore.DeleteResult, error)
	Delete(ctx context.Context, infoHash string) error
}

// FindFile mirrors findTorboxFile: the file at filePath, else one whose path
// ends in "/"+filePath (TorBox added a root folder), else one with the same
// base name and, when size >= 0, the same size. It returns nil when none
// matches.
func FindFile(files []torbox.File, filePath string, size int64) *torbox.File {
	for i := range files {
		if files[i].Name == filePath {
			return &files[i]
		}
	}
	for i := range files {
		if strings.HasSuffix(files[i].Name, "/"+filePath) {
			return &files[i]
		}
	}
	base := path.Base(filePath)
	for i := range files {
		if files[i].ShortName == base && (size < 0 || files[i].Size == size) {
			return &files[i]
		}
	}
	return nil
}

// ClientIP is the first X-Forwarded-For entry, else the host of the
// connection's remote address, else "".
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := strings.TrimSpace(first); ip != "" {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	if net.ParseIP(r.RemoteAddr) != nil {
		return r.RemoteAddr
	}
	return ""
}

var failedState = regexp.MustCompile(`(?i)^(failed|error)`)

// redirect sends a 302 with no body: Go's http.Redirect would echo the
// location (a CDN link carrying the TorBox key) in an HTML body.
func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusFound)
}

func redirectToPlaceholder(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	redirect(w, stream.RequestBase(r, config.From(ctx))+"/"+static.PlaceholderFile)
}

// noteClick records what is being watched from a torrent that is on TorBox now,
// and has it started when it waits in the queue. requested is when the user
// asked for it.
func (p *player) noteClick(ctx context.Context, infoHash string, q playQuery, requested time.Time, res torboxstore.Result) {
	// A failure only makes the cleanup keep more.
	if err := p.deps.Torbox.SetLastVideo(ctx, infoHash, q.imdbID); err != nil {
		slog.WarnContext(ctx, "Could not store the last played video of a TorBox torrent", "info_hash", infoHash, "error", err)
	}
	if res.Torrent == nil || !res.Torrent.DownloadFinished {
		p.noteUnfinished(infoHash)
	}
	if res.Torrent == nil && p.deps.OnQueued != nil {
		p.deps.OnQueued(infoHash, requested)
	}
}

// noteUnfinished makes the stream list look for the torrent on TorBox until it
// is ready.
func (p *player) noteUnfinished(infoHash string) {
	if p.deps.OnUnfinished != nil {
		p.deps.OnUnfinished(infoHash)
	}
}

// finishCanceled finishes a click whose request was canceled before its torrent
// was known to be on TorBox. The upload goes on without the request, and the
// player may never ask for this release again: without this, nobody would start
// it once it is queued. It records no view. On shutdown it does nothing.
func (p *player) finishCanceled(ctx context.Context, infoHash string, q playQuery, requested time.Time) {
	if p.deps.Stopping != nil && p.deps.Stopping.Err() != nil {
		return
	}
	p.deps.Finisher.run(ctx, func(ctx context.Context) {
		// Joins the running upload.
		res, err := p.deps.Torbox.Ensure(ctx, infoHash, q.sourceID, true)
		if err != nil {
			slog.WarnContext(ctx, "Could not finish a canceled TorBox play", "info_hash", infoHash, "error", err)
			return
		}
		p.noteClick(ctx, infoHash, q, requested, res)
		slog.InfoContext(ctx, "Finished a canceled TorBox play", "info_hash", infoHash, "queued", res.QueuedID != 0)
	})
}

// getTorbox plays q through TorBox: the placeholder video while TorBox
// downloads or queues it, then a redirect to the file's CDN link. A release
// the click guard refuses still plays when it is on the account, but is not
// uploaded.
// ctx is the request's work context (see workContext).
func (p *player) getTorbox(ctx context.Context, w http.ResponseWriter, r *http.Request, q playQuery) (err error) {
	playStart := time.Now()
	ctx, span := telemetry.Start(ctx, "torbox.play", telemetry.Bool("range", r.Header.Get("Range") != ""),
		telemetry.Bool("finished", false))
	defer func() {
		if err != nil {
			span.Fail()
		}
		span.End()
		telemetry.Play(time.Since(playStart), "torbox")
	}()
	infoHash := strings.ToLower(q.infoHash)
	userID := auth.UserFrom(ctx).ID
	// First of all, so that a slow, failing or canceled request holds the
	// title as well.
	clicked, leave := p.guard.enter(userID, q.imdbID, infoHash)
	defer leave()
	span.Set(telemetry.Bool("clicked", clicked))
	if clicked {
		// TS order: the view is recorded before TorBox is asked.
		if err := p.deps.Torrents.RecordView(ctx, userID, infoHash); err != nil {
			if ctx.Err() != nil {
				p.finishCanceled(ctx, infoHash, q, playStart)
			}
			return err
		}
	}
	ensureStart := time.Now()
	res, err := p.deps.Torbox.Ensure(ctx, infoHash, q.sourceID, clicked)
	ensureDur := time.Since(ensureStart)
	if err != nil {
		if clicked && errors.Is(err, context.Canceled) {
			p.finishCanceled(ctx, infoHash, q, playStart)
		}
		return err
	}
	if clicked {
		// Only the request that counts as the click: a release the player
		// merely passed by says nothing about what is being watched. From here
		// on the click is noted here, also when the player just gave up.
		p.noteClick(context.WithoutCancel(ctx), infoHash, q, playStart, res)
	}
	tor := res.Torrent
	if tor == nil {
		if clicked {
			slog.InfoContext(ctx, "TorBox playback waits in the queue", "info_hash", infoHash)
		} else {
			slog.InfoContext(ctx, "Not uploading another release of a title that was just requested", "info_hash", infoHash)
		}
		redirectToPlaceholder(ctx, w, r)
		return nil
	}
	if !clicked {
		// Only now: a release the player merely passed by was not watched.
		if err := p.deps.Torrents.RecordView(ctx, userID, infoHash); err != nil {
			return err
		}
	}
	if failedState.MatchString(tor.DownloadState) {
		return httpx.Errorf(http.StatusBadGateway, `TorBox could not download "%s": %s`, tor.Name, tor.DownloadState)
	}
	if !tor.DownloadFinished {
		p.noteUnfinished(infoHash) // also for a release that is not the click
		slog.InfoContext(ctx, fmt.Sprintf(`TorBox is still downloading "%s" (%d%%, %s)`, tor.Name, int(math.Round(tor.Progress*100)), tor.DownloadState))
		redirectToPlaceholder(ctx, w, r)
		return nil
	}
	file := FindFile(tor.Files, q.filePath, -1)
	if file == nil {
		return fileNotFound(q.infoHash, tor.Name, q.filePath)
	}
	key, err := p.deps.Torbox.APIKey(ctx)
	if err != nil {
		return err
	}
	span.Set(telemetry.Bool("finished", true))
	linkStart := time.Now()
	link, err := p.deps.TorboxClient.DownloadLink(ctx, key, tor.ID, file.ID, ClientIP(r))
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "TorBox playback", "ensure_ms", ensureDur.Milliseconds(), "link_ms", time.Since(linkStart).Milliseconds(),
		"range", r.Header.Get("Range"))
	redirect(w, link)
	return nil
}
