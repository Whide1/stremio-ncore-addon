// Package web forwards every path the server's own routes do not answer to
// the client container (CLIENT_URL), which serves the built React app.
package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

const (
	dialTimeout = 2 * time.Second
	// loopHeader marks requests this proxy forwards, so a CLIENT_URL that
	// points back at the server is answered instead of proxied forever.
	loopHeader = "X-Stremio-Ncore-Proxy"
)

// responseHeaderTimeout is a variable so tests can shorten it.
var responseHeaderTimeout = 5 * time.Second

// Handler proxies GET and HEAD requests to clientURL (other methods get
// 405). The Cookie and Authorization request headers are not forwarded, so
// the client container never sees the session. With a nil clientURL every
// request gets 503. A client that cannot be reached gets 502 and one warning,
// which names the method, the path and the error, never headers or the query.
func Handler(clientURL *url.URL, logger *slog.Logger) http.Handler {
	if clientURL == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plain(w, "web UI not configured: set CLIENT_URL", http.StatusServiceUnavailable)
		})
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.Proxy = nil // HTTP_PROXY and friends must not capture web UI traffic
	transport.TLSHandshakeTimeout = dialTimeout
	transport.ResponseHeaderTimeout = responseHeaderTimeout

	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(clientURL)
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
			r.Out.Header.Set(loopHeader, "1")
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) { // the client went away; not an outage
				plain(w, "web UI unavailable", http.StatusBadGateway)
				return
			}
			logger.Warn("Web UI unavailable", "method", r.Method, "path", r.URL.Path, "error", err)
			plain(w, "web UI unavailable", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			plain(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get(loopHeader) != "" {
			logger.Warn("Web UI proxy loop: CLIENT_URL points at this server", "method", r.Method, "path", r.URL.Path)
			plain(w, "web UI misconfigured: CLIENT_URL points at this server", http.StatusLoopDetected)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// plain answers with text exactly as given, without a trailing newline.
func plain(w http.ResponseWriter, text string, status int) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}
