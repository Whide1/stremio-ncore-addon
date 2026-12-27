// Package tlsserver provides the HTTPS listener's certificates: the
// local-ip wildcard certificate, fetched from the local-ip keys endpoint.
// It mirrors the HTTPS service of the TypeScript server (≤ 0.10).
package tlsserver

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
)

// cacheFor is how long fetched keys are reused, counted from the fetch start.
const cacheFor = time.Hour

// maxKeysBody bounds the keys response.
const maxKeysBody = 1 << 20

// errKeysUnavailable is the TS error message.
var errKeysUnavailable = errors.New("Local IP keys not available")

// Certs serves the local-ip certificate for TLS handshakes.
type Certs struct {
	// Hostname is the local-ip domain; an SNI containing it gets the certificate.
	Hostname string
	// KeysURL returns {privkey, cert, chain, fullchain}.
	KeysURL string
	// HTTP fetches the keys; nil means a client with a 10 s timeout.
	HTTP *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu        sync.Mutex
	cert      *tls.Certificate
	fetchedAt time.Time
}

// GetCertificate is a tls.Config.GetCertificate. Handshakes for any other
// hostname fail at once (the TS server never answers them).
func (c *Certs) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if hello.ServerName == "" || !strings.Contains(hello.ServerName, c.Hostname) {
		return nil, fmt.Errorf("no certificate for server name %q", hello.ServerName)
	}
	ctx := hello.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	cert, err := c.localIPCert(ctx)
	if err != nil {
		slog.Error(errKeysUnavailable.Error())
		return nil, errKeysUnavailable
	}
	return cert, nil
}

// localIPCert returns the cached certificate or fetches a new one. Failures
// are logged and not cached.
func (c *Certs) localIPCert(ctx context.Context) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cert != nil && now.Sub(c.fetchedAt) < cacheFor {
		return c.cert, nil
	}
	slog.Debug("Fetching local-ip keys")
	cert, err := c.fetch(ctx)
	if err != nil {
		return nil, err
	}
	slog.Debug("Found local-ip keys")
	c.cert, c.fetchedAt = cert, now
	return cert, nil
}

// keysResponse is the local-ip keys shape; every field is required.
type keysResponse struct {
	Privkey   *string `json:"privkey"`
	Cert      *string `json:"cert"`
	Chain     *string `json:"chain"`
	Fullchain *string `json:"fullchain"`
}

func (r keysResponse) missing() []string {
	var m []string
	for _, f := range []struct {
		name string
		v    *string
	}{{"privkey", r.Privkey}, {"cert", r.Cert}, {"chain", r.Chain}, {"fullchain", r.Fullchain}} {
		if f.v == nil {
			m = append(m, f.name)
		}
	}
	return m
}

func (c *Certs) fetch(ctx context.Context) (*tls.Certificate, error) {
	host := c.keysHost()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.KeysURL, nil)
	if err != nil {
		slog.Error("Failed to fetch local IP keys: invalid keys URL", "host", host)
		return nil, errors.New("invalid keys URL")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		// *url.Error carries the full URL; log only the cause.
		err = httpx.BareCause(err)
		slog.Error("Failed to fetch local IP keys: "+err.Error(), "host", host)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		slog.Error("Failed to fetch local IP keys", "host", host, "status", resp.StatusCode)
		return nil, fmt.Errorf("keys endpoint returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeysBody))
	if err != nil {
		slog.Error("Failed to fetch local IP keys: "+err.Error(), "host", host)
		return nil, err
	}
	var keys keysResponse
	if err := json.Unmarshal(body, &keys); err != nil {
		slog.Error("Failed to parse local IP keys", "host", host, "error", err)
		return nil, err
	}
	if m := keys.missing(); len(m) > 0 {
		slog.Error("Failed to parse local IP keys", "host", host, "missing", strings.Join(m, ","))
		return nil, fmt.Errorf("keys response missing %s", strings.Join(m, ","))
	}
	cert, err := tls.X509KeyPair([]byte(*keys.Cert+"\n"+*keys.Chain), []byte(*keys.Privkey))
	if err != nil {
		// The tls error never includes key material.
		slog.Error("Failed to load local IP keys", "host", host, "error", err)
		return nil, err
	}
	return &cert, nil
}

// keysHost is the keys URL's scheme and host, the only part that is logged.
func (c *Certs) keysHost() string {
	u, err := url.Parse(c.KeysURL)
	if err != nil {
		return "<invalid url>"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

func (c *Certs) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultClient
}

var defaultClient = &http.Client{Timeout: 10 * time.Second}

func (c *Certs) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
