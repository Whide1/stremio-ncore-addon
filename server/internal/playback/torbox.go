package playback

import (
	"context"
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
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

// TorboxPlayer gets torrents onto TorBox. *torboxstore.Store implements it.
type TorboxPlayer interface {
	// Ensure returns the TorBox torrent, uploading it from nCore if needed.
	Ensure(ctx context.Context, infoHash, sourceID string) (*torbox.Torrent, error)
	// APIKey returns the TorBox key; it must never be logged or returned.
	APIKey(ctx context.Context) (string, error)
}

// TorboxStats lists the TorBox torrents. *torboxstore.Store implements it.
type TorboxStats interface {
	Stats(ctx context.Context) ([]torrentstore.Summary, error)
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

// getTorbox plays q through TorBox: the placeholder video while TorBox
// downloads, then a redirect to the file's CDN link.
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
	// TS order: the view is recorded before TorBox is asked.
	if err := p.deps.Torrents.RecordView(ctx, auth.UserFrom(ctx).ID, infoHash); err != nil {
		return err
	}
	ensureStart := time.Now()
	tor, err := p.deps.Torbox.Ensure(ctx, infoHash, q.sourceID)
	ensureDur := time.Since(ensureStart)
	if err != nil {
		return err
	}
	if failedState.MatchString(tor.DownloadState) {
		return httpx.Errorf(http.StatusBadGateway, `TorBox could not download "%s": %s`, tor.Name, tor.DownloadState)
	}
	if !tor.DownloadFinished {
		slog.InfoContext(ctx, fmt.Sprintf(`TorBox is still downloading "%s" (%d%%, %s)`, tor.Name, int(math.Round(tor.Progress*100)), tor.DownloadState))
		redirect(w, stream.RequestBase(r, config.From(ctx))+"/"+static.PlaceholderFile)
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
