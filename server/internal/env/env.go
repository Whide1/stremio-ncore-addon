// Package env loads and validates the server configuration from environment
// variables. It accepts the same .env file as the TypeScript server (≤ 0.10).
package env

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Env struct {
	LogLevel string
	NodeEnv  string

	Port        int
	HTTPSPort   int
	TorrentPort int
	UTPEnabled  bool

	DownloadWholeFileThreshold  float64
	PreloadTorrentThreshold     float64
	PreloadTorrentFileThreshold float64

	AddonDir        string
	DownloadsDir    string
	TorrentCacheDir string

	NcoreUsername string
	NcorePassword string
	NcoreURL      string

	TorboxAPIURL    string
	CinemetaURL     string
	LocalIPHostname string
	LocalIPKeysURL  string

	// WebDir is the directory with the built web UI, served by the server
	// itself. Empty when WEB_DIR is unset.
	WebDir string
	// ClientURL is a dev server to forward pages to when WebDir is empty (for
	// example Vite); nil when CLIENT_URL is unset.
	ClientURL *url.URL

	// OtelEndpoint is OTEL_EXPORTER_OTLP_ENDPOINT, the collector telemetry is
	// sent to. Empty turns telemetry off.
	OtelEndpoint string
	// OtelDisabled is true when OTEL_SDK_DISABLED is "true" (any case, as the
	// OpenTelemetry specification says); telemetry is then off whatever the
	// endpoint.
	OtelDisabled bool
}

var logLevels = []string{"debug", "info", "warn", "error", "fatal"}

// Load reads the configuration with lookup (normally os.LookupEnv). It returns
// every validation problem at once, joined into one error.
func Load(lookup func(string) (string, bool)) (*Env, error) {
	p := parser{lookup: lookup}
	e := &Env{
		LogLevel:                    p.oneOf("LOG_LEVEL", "info", logLevels),
		NodeEnv:                     p.oneOf("NODE_ENV", "development", []string{"development", "production", "test"}),
		Port:                        p.int("PORT", 3000),
		HTTPSPort:                   p.int("HTTPS_PORT", 3443),
		TorrentPort:                 p.int("TORRENT_PORT", 6881),
		UTPEnabled:                  p.bool("UTP_ENABLED", false),
		DownloadWholeFileThreshold:  p.fraction("DOWNLOAD_WHOLE_FILE_THRESHOLD", 0.2),
		PreloadTorrentThreshold:     p.fraction("PRELOAD_TORRENT_THRESHOLD", 0.9),
		PreloadTorrentFileThreshold: p.fraction("PRELOAD_TORRENT_FILE_THRESHOLD", 0.2),
		AddonDir:                    p.string("ADDON_DIR", "/addon"),
		NcoreUsername:               p.required("NCORE_USERNAME"),
		NcorePassword:               p.required("NCORE_PASSWORD"),
		NcoreURL:                    p.url("NCORE_URL", "https://ncore.pro"),
		TorboxAPIURL:                p.url("TORBOX_API_URL", "https://api.torbox.app"),
		CinemetaURL:                 p.url("CINEMETA_URL", "https://v3-cinemeta.strem.io"),
		LocalIPHostname:             p.string("LOCAL_IP_HOSTNAME", "local-ip.medicmobile.org"),
		LocalIPKeysURL:              p.url("LOCAL_IP_KEYS_URL", "https://local-ip.medicmobile.org/keys"),
	}
	e.WebDir = p.string("WEB_DIR", "")
	e.ClientURL = p.optionalURL("CLIENT_URL")
	if u := p.optionalURL("OTEL_EXPORTER_OTLP_ENDPOINT"); u != nil {
		e.OtelEndpoint = u.String()
	}
	if v, _ := lookup("OTEL_SDK_DISABLED"); strings.EqualFold(v, "true") {
		e.OtelDisabled = true
	}
	if len(p.errs) > 0 {
		return nil, errors.Join(p.errs...)
	}
	// Like the TS server, DOWNLOADS_DIR is always derived from ADDON_DIR.
	e.DownloadsDir = DownloadsDirFor(e.AddonDir)
	e.TorrentCacheDir = filepath.Join(e.AddonDir, "cache", "torrents")
	return e, nil
}

// LoadFromOS loads the configuration from the process environment.
func LoadFromOS() (*Env, error) { return Load(os.LookupEnv) }

type parser struct {
	lookup func(string) (string, bool)
	errs   []error
}

func (p *parser) get(key string) (string, bool) {
	v, ok := p.lookup(key)
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

func (p *parser) fail(key, format string, args ...any) {
	p.errs = append(p.errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
}

func (p *parser) string(key, def string) string {
	if v, ok := p.get(key); ok {
		return v
	}
	return def
}

func (p *parser) required(key string) string {
	v, ok := p.get(key)
	if !ok {
		p.fail(key, "is required")
	}
	return v
}

func (p *parser) oneOf(key, def string, allowed []string) string {
	v := p.string(key, def)
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	p.fail(key, "must be one of %s, got %q", strings.Join(allowed, ", "), v)
	return def
}

func (p *parser) int(key string, def int) int {
	v, ok := p.get(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		p.fail(key, "must be a number, got %q", v)
		return def
	}
	return n
}

// bool accepts the same values as zod's stringbool.
func (p *parser) bool(key string, def bool) bool {
	v, ok := p.get(key)
	if !ok {
		return def
	}
	switch strings.ToLower(v) {
	case "true", "1", "yes", "on", "y", "enabled":
		return true
	case "false", "0", "no", "off", "n", "disabled":
		return false
	}
	p.fail(key, "must be a boolean, got %q", v)
	return def
}

func (p *parser) fraction(key string, def float64) float64 {
	v, ok := p.get(key)
	if !ok {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		p.fail(key, "must be a number, got %q", v)
		return def
	}
	if f < 0 || f > 1 {
		p.fail(key, "must be between 0 and 1, got %v", f)
		return def
	}
	return f
}

func (p *parser) url(key, def string) string {
	v := p.string(key, def)
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		p.fail(key, "must be a valid URL, got %q", v)
		return def
	}
	return v
}

// optionalURL returns the http(s) URL in key, or nil when it is unset or empty.
func (p *parser) optionalURL(key string) *url.URL {
	v, ok := p.get(key)
	if !ok {
		return nil
	}
	if p.url(key, "") == "" {
		return nil
	}
	u, _ := url.Parse(v)
	if u.Scheme != "http" && u.Scheme != "https" {
		p.fail(key, "must use http or https, got %q", v)
		return nil
	}
	return u
}
