package env

import (
	"strings"
	"testing"
)

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	e, err := Load(lookupFrom(map[string]string{
		"NCORE_USERNAME": "user",
		"NCORE_PASSWORD": "pass",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e.Port != 3000 || e.HTTPSPort != 3443 || e.TorrentPort != 6881 {
		t.Errorf("unexpected ports: %d %d %d", e.Port, e.HTTPSPort, e.TorrentPort)
	}
	if e.DownloadsDir != "/addon/downloads" || e.TorrentCacheDir != "/addon/cache/torrents" {
		t.Errorf("unexpected dirs: %q %q", e.DownloadsDir, e.TorrentCacheDir)
	}
	if e.PreloadTorrentThreshold != 0.9 || e.UTPEnabled {
		t.Errorf("unexpected defaults: %+v", e)
	}
}

func TestLoadOverrides(t *testing.T) {
	e, err := Load(lookupFrom(map[string]string{
		"NCORE_USERNAME":            "user",
		"NCORE_PASSWORD":            "pass",
		"PORT":                      "8080",
		"UTP_ENABLED":               "true",
		"ADDON_DIR":                 "/data",
		"PRELOAD_TORRENT_THRESHOLD": "0.5",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e.Port != 8080 || !e.UTPEnabled || e.PreloadTorrentThreshold != 0.5 {
		t.Errorf("overrides not applied: %+v", e)
	}
	if e.DownloadsDir != "/data/downloads" {
		t.Errorf("DownloadsDir = %q", e.DownloadsDir)
	}
}

func TestLoadReportsAllErrors(t *testing.T) {
	_, err := Load(lookupFrom(map[string]string{
		"PORT":                      "abc",
		"PRELOAD_TORRENT_THRESHOLD": "2",
		"NCORE_URL":                 "not a url",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, key := range []string{"NCORE_USERNAME", "NCORE_PASSWORD", "PORT", "PRELOAD_TORRENT_THRESHOLD", "NCORE_URL"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s: %v", key, err)
		}
	}
}

func TestLogLevels(t *testing.T) {
	base := map[string]string{"NCORE_USERNAME": "u", "NCORE_PASSWORD": "p"}
	for _, tc := range []struct {
		level string
		ok    bool
	}{{"warn", true}, {"debug", true}, {"fatal", true}, {"warning", false}, {"trace", false}} {
		m := map[string]string{"LOG_LEVEL": tc.level}
		for k, v := range base {
			m[k] = v
		}
		_, err := Load(lookupFrom(m))
		if (err == nil) != tc.ok {
			t.Errorf("LOG_LEVEL=%s: err = %v, want ok=%v", tc.level, err, tc.ok)
		}
	}
}

func TestClientURL(t *testing.T) {
	base := map[string]string{"NCORE_USERNAME": "u", "NCORE_PASSWORD": "p"}
	with := func(v string, set bool) map[string]string {
		m := map[string]string{}
		for k, val := range base {
			m[k] = val
		}
		if set {
			m["CLIENT_URL"] = v
		}
		return m
	}

	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
		ok   bool
	}{
		{"unset", with("", false), "", true},
		{"empty", with("", true), "", true},
		{"http", with("http://client:8080", true), "http://client:8080", true},
		{"https", with("https://client.example", true), "https://client.example", true},
		{"not a url", with("not a url", true), "", false},
		{"ftp", with("ftp://client:21", true), "", false},
		{"no scheme", with("client:8080", true), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := Load(lookupFrom(tc.env))
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if !tc.ok {
				if !strings.Contains(err.Error(), "CLIENT_URL") {
					t.Errorf("error does not mention CLIENT_URL: %v", err)
				}
				return
			}
			if tc.want == "" {
				if e.ClientURL != nil {
					t.Errorf("ClientURL = %v, want nil", e.ClientURL)
				}
			} else if e.ClientURL == nil || e.ClientURL.String() != tc.want {
				t.Errorf("ClientURL = %v, want %s", e.ClientURL, tc.want)
			}
		})
	}
}

func TestOtelEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		ok          bool
	}{
		{"unset", "", true},
		{"http", "http://lgtm:4318", true},
		{"https", "https://collector.example.com", true},
		{"no scheme", "lgtm:4318", false},
		{"other scheme", "grpc://lgtm:4317", false},
		{"not a URL", "://", false},
	} {
		m := map[string]string{"NCORE_USERNAME": "u", "NCORE_PASSWORD": "p"}
		if tc.value != "" {
			m["OTEL_EXPORTER_OTLP_ENDPOINT"] = tc.value
		}
		e, err := Load(lookupFrom(m))
		if tc.ok != (err == nil) {
			t.Errorf("%s: err = %v", tc.name, err)
			continue
		}
		if err != nil && !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_ENDPOINT") {
			t.Errorf("%s: error does not name the variable: %v", tc.name, err)
		}
		if err == nil && e.OtelEndpoint != tc.value {
			t.Errorf("%s: OtelEndpoint = %q", tc.name, e.OtelEndpoint)
		}
	}
}

func TestOtelSDKDisabled(t *testing.T) {
	for value, want := range map[string]bool{"": false, "true": true, "TRUE": true, "True": true, "false": false, "1": false, "yes": false} {
		m := map[string]string{"NCORE_USERNAME": "u", "NCORE_PASSWORD": "p"}
		if value != "" {
			m["OTEL_SDK_DISABLED"] = value
		}
		e, err := Load(lookupFrom(m))
		if err != nil {
			t.Fatal(err)
		}
		if e.OtelDisabled != want {
			t.Errorf("OTEL_SDK_DISABLED=%q: OtelDisabled = %v, want %v", value, e.OtelDisabled, want)
		}
	}
}
