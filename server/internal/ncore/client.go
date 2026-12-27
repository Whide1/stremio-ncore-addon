package ncore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/fetch"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
)

// Request deadlines. The TS server sets 5 s on the details page and the
// accessibility check; search pages, login and hitnrun.php have none there,
// we give them pageTimeout so a hung nCore cannot block a request forever.
const (
	detailsTimeout    = 5 * time.Second
	accessibleTimeout = 5 * time.Second
	pageTimeout       = 10 * time.Second
)

const loginFailed = "Failed to get cookies from nCore"

// Client talks to nCore. Use New for the defaults; tests may swap fields.
type Client struct {
	BaseURL  string
	Username string
	Password string
	// HTTP is used for login, hitnrun.php and the accessibility check. It
	// must not follow redirects (login reads Set-Cookie from the 302);
	// hitnrun.php and the accessibility check follow them on a copy, as
	// the TS server's fetch does.
	HTTP *http.Client
	// SearchPages and DetailPages are cached clients for torrents.php
	// search and details pages. Each cache stores only bodies that look
	// like a real page of its kind, so a logged-out or maintenance page is
	// never replayed after a re-login.
	SearchPages *http.Client
	DetailPages *http.Client
	Torrents    *fetch.TorrentFetcher
	Now         func() time.Time

	// details keeps parsed torrent details on disk; nil turns it off (see
	// UseDetailsDir).
	details *detailsStore

	// login holds one token; whoever holds it may read or refresh the
	// cookie cache. A channel instead of a mutex lets waiters give up when
	// their context ends.
	loginInit     sync.Once
	login         chan struct{}
	cookies       string
	cookiesExpire time.Time
}

// New returns a client with the production transports: a non-redirecting
// client for login, 15 min page caches that keep only valid pages, and the
// batched, retrying torrent fetcher.
func New(baseURL, username, password string) *Client {
	return &Client{
		BaseURL:  strings.TrimSuffix(baseURL, "/"),
		Username: username,
		Password: password,
		HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		SearchPages: fetch.NewCachedClientIf(fetch.CacheTTL, keepSearchPage),
		DetailPages: fetch.NewCachedClientIf(fetch.CacheTTL, keepDetailsPage),
		Torrents:    fetch.NewTorrentFetcher(),
		Now:         time.Now,
	}
}

// LoginError says why nCore did not log us in. It never holds cookie
// values or credentials.
type LoginError struct {
	Reason string
	Status int
}

func (e *LoginError) Error() string {
	return fmt.Sprintf("nCore login: %s (status %d)", e.Reason, e.Status)
}

// TorrentNotFoundError means nCore has no torrent with the ID.
type TorrentNotFoundError struct{ ID string }

func (e *TorrentNotFoundError) Error() string {
	return "Torrent with nCore ID " + e.ID + " not found"
}

func (c *Client) lockLogin(ctx context.Context) error {
	c.loginInit.Do(func() { c.login = make(chan struct{}, 1) })
	select {
	case c.login <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Cookies returns the nCore session cookies as a Cookie header value,
// logging in when the cached ones are missing or expire within 1 s. Every
// failure is a 500 *httpx.Error "Failed to get cookies from nCore".
func (c *Client) Cookies(ctx context.Context) (string, error) {
	if err := c.lockLogin(ctx); err != nil {
		return "", httpx.Internal(loginFailed, err)
	}
	defer func() { <-c.login }()

	if c.cookies != "" && c.cookiesExpire.After(c.Now().Add(time.Second)) {
		return c.cookies, nil
	}
	loginStart := time.Now()
	lctx, span := telemetry.Start(ctx, "ncore.login")
	cookies, expires, err := c.doLogin(lctx)
	if err != nil {
		span.Fail()
	}
	span.End()
	telemetry.Ncore(time.Since(loginStart), "login")
	if err != nil {
		return "", httpx.Internal(loginFailed, err)
	}
	c.cookies, c.cookiesExpire = cookies, expires
	slog.DebugContext(ctx, "successfully fetched nCore cookies")
	return cookies, nil
}

func (c *Client) doLogin(ctx context.Context) (string, time.Time, error) {
	slog.DebugContext(ctx, "fetching nCore cookies")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, kv := range [][2]string{
		{"set_lang", "hu"},
		{"submitted", "1"},
		{"nev", c.Username},
		{"pass", c.Password},
		{"ne_leptessen_ki", "1"},
	} {
		if err := mw.WriteField(kv[0], kv[1]); err != nil {
			return "", time.Time{}, err
		}
	}
	if err := mw.Close(); err != nil {
		return "", time.Time{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/login.php", &body)
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	resp.Body.Close()

	set := resp.Cookies()
	if len(set) == 0 {
		return "", time.Time{}, &LoginError{Reason: "no Set-Cookie header received", Status: resp.StatusCode}
	}
	var pass *http.Cookie
	parts := make([]string, len(set))
	for i, ck := range set {
		parts[i] = ck.Name + "=" + ck.Value
		if ck.Name == "pass" && pass == nil {
			pass = ck
		}
	}
	if pass == nil || pass.Value == "deleted" {
		return "", time.Time{}, &LoginError{Reason: "no pass cookie found", Status: resp.StatusCode}
	}
	// No Expires: the zero time, so the next call logs in again (like TS,
	// whose cache check fails without an expiry date).
	return strings.Join(parts, "; "), pass.Expires, nil
}

// get sends a GET with the nCore cookies and a deadline, returning the
// status and body.
func (c *Client) get(ctx context.Context, hc *http.Client, url, cookies string, timeout time.Duration) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Cookie", cookies)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, buf.Bytes(), nil
}

// following returns a copy of HTTP that follows redirects.
func (c *Client) following() *http.Client {
	hc := *c.HTTP
	hc.CheckRedirect = nil
	return &hc
}

// IsAccessible reports whether nCore answers torrents.php with a 2xx after
// logging in.
func (c *Client) IsAccessible(ctx context.Context) bool {
	cookies, err := c.Cookies(ctx)
	if err != nil {
		// The *httpx.Error message is generic; log the cause (a LoginError
		// or network error, never cookies or credentials) too.
		slog.Error("failed to access nCore", "error", err, "cause", errors.Unwrap(err))
		return false
	}
	status, _, err := c.get(ctx, c.following(), c.BaseURL+"/torrents.php", cookies, accessibleTimeout)
	if err != nil {
		slog.Error("failed to access nCore", "error", err)
		return false
	}
	if status < 200 || status > 299 {
		slog.Warn("nCore is not accessible", "status", status)
		return false
	}
	slog.Info("nCore is accessible")
	return true
}
