// Package fetch holds the HTTP transports (cache, retry, batch) and the
// torrent downloader built on them. It mirrors src/server/utils/undici.ts,
// src/server/utils/batch-interceptor.ts and fetchTorrent in
// src/server/app/torrent/torrent-file.utils.ts.
package fetch

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"time"
)

type cacheEntry struct {
	status    int
	proto     string
	header    http.Header
	body      []byte
	expiresAt time.Time
}

type cacheTransport struct {
	next http.RoundTripper
	ttl  time.Duration
	now  func() time.Time
	keep func(*http.Response, []byte) bool

	mu      sync.Mutex
	entries map[string]*cacheEntry
}

// NewCache returns an in-memory cache in front of next: GET and HEAD
// responses with a 2xx status are kept for ttl, keyed by method and URL.
// Each hit replays the stored body as a fresh io.ReadCloser.
//
// Unlike the TS server's undici cache (SQLite file, honours Cache-Control),
// this cache is in memory and stores every 2xx response for ttl.
func NewCache(next http.RoundTripper, ttl time.Duration) http.RoundTripper {
	return newCache(next, ttl, time.Now)
}

// NewCacheIf is NewCache that stores a 2xx response only when keep returns
// true for it and its full body. keep is not called for non-2xx responses
// or cache hits. A response that is not kept is still returned to the
// caller, with its body replayed.
//
// It lets a caller refuse to cache pages that are 2xx but wrong, such as
// nCore's logged-out or maintenance HTML.
func NewCacheIf(next http.RoundTripper, ttl time.Duration, keep func(*http.Response, []byte) bool) http.RoundTripper {
	c := newCache(next, ttl, time.Now)
	c.keep = keep
	return c
}

func newCache(next http.RoundTripper, ttl time.Duration, now func() time.Time) *cacheTransport {
	return &cacheTransport{next: next, ttl: ttl, now: now, entries: map[string]*cacheEntry{}}
}

func (c *cacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return c.next.RoundTrip(req)
	}
	key := req.Method + " " + req.URL.String()

	c.mu.Lock()
	e, ok := c.entries[key]
	if ok && !c.now().Before(e.expiresAt) {
		delete(c.entries, key)
		ok = false
	}
	c.mu.Unlock()
	if ok {
		return e.response(req), nil
	}

	resp, err := c.next.RoundTrip(req)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if c.keep != nil && !c.keep(resp, body) {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		return resp, nil
	}
	e = &cacheEntry{
		status: resp.StatusCode,
		proto:  resp.Proto,
		header: resp.Header.Clone(),
		body:   body,
	}
	c.mu.Lock()
	now := c.now()
	e.expiresAt = now.Add(c.ttl)
	for k, old := range c.entries { // drop expired entries so memory stays bounded by the TTL window
		if !now.Before(old.expiresAt) {
			delete(c.entries, k)
		}
	}
	c.entries[key] = e
	c.mu.Unlock()
	return e.response(req), nil
}

func (e *cacheEntry) response(req *http.Request) *http.Response {
	return &http.Response{
		Status:        http.StatusText(e.status),
		StatusCode:    e.status,
		Proto:         e.proto,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        e.header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(e.body)),
		ContentLength: int64(len(e.body)),
		Request:       req,
	}
}
