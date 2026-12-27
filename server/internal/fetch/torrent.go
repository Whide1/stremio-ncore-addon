package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
)

// Torrent download settings, from torrent-file.utils.ts and ncore.constants.ts.
const (
	CacheTTL       = 15 * time.Minute
	torrentRetries = 2
	torrentMinWait = 250 * time.Millisecond
	torrentFactor  = 2
	batchSize      = 15
	batchDelay     = 200 * time.Millisecond
	TorrentTimeout = 5 * time.Second
)

// TorrentFetcher downloads and parses .torrent files.
type TorrentFetcher struct {
	Client *http.Client
	// Timeout starts when the request is first dispatched to the network
	// (not while it waits in the batch queue) and covers retries.
	Timeout time.Duration
}

// NewTorrentFetcher returns a fetcher with the chain
// cache (15 min) → retry (2, 250 ms, ×2) → batch (15, 200 ms) → http.DefaultTransport
// and a 5 s network timeout.
func NewTorrentFetcher() *TorrentFetcher {
	rt := NewCache(
		NewRetry(
			NewBatch(http.DefaultTransport, batchSize, batchDelay),
			torrentRetries, torrentMinWait, torrentFactor),
		CacheTTL)
	return &TorrentFetcher{Client: &http.Client{Transport: rt}, Timeout: TorrentTimeout}
}

// NewCachedClient returns a client with only the in-memory cache, for nCore pages.
func NewCachedClient(ttl time.Duration) *http.Client {
	return &http.Client{Transport: NewCache(http.DefaultTransport, ttl)}
}

// NewCachedClientIf is NewCachedClient whose cache stores a 2xx response
// only when keep returns true (see NewCacheIf). The client has no timeout:
// callers set a deadline on the request context.
func NewCachedClientIf(ttl time.Duration, keep func(*http.Response, []byte) bool) *http.Client {
	return &http.Client{Transport: NewCacheIf(http.DefaultTransport, ttl, keep)}
}

// Download fetches rawURL and parses it as a .torrent file. Errors and logs
// name only scheme, host and path: nCore download URLs carry a passkey in
// the query.
func (f *TorrentFetcher) Download(ctx context.Context, rawURL string) ([]byte, *torrentfile.Details, error) {
	safe := RedactURL(rawURL)
	slog.Debug("fetching and parsing torrent", "url", safe)

	ctx, cancel := WithDispatchTimeout(ctx, f.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch torrent %s: invalid request", safe)
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch torrent %s: %w", safe, f.cause(ctx, err))
	}
	defer resp.Body.Close()
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		t.status.Store(int32(resp.StatusCode))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, nil, fmt.Errorf("fetch torrent %s: status %d", safe, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch torrent %s: read body: %w", safe, f.cause(ctx, err))
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		return nil, nil, fmt.Errorf("parse torrent %s: %w", safe, err)
	}
	return b, d, nil
}

// cause strips *url.Error (its message holds the full URL) and reports the
// network timeout instead of a bare "context canceled".
func (f *TorrentFetcher) cause(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), ErrDispatchTimeout) {
		return fmt.Errorf("timed out after %v", f.Timeout)
	}
	return httpx.BareCause(err)
}

// RedactURL returns scheme://host/path of raw, dropping query, fragment and
// user info; unparsable input becomes "<invalid url>".
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}
