// Package config holds the addon configuration: model, store, validation and
// the /api/config handlers.
package config

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	TargetLocal  = "local"
	TargetTorbox = "torbox"
)

// Config is the public view of the configuration. The TorBox key is never
// serialised.
type Config struct {
	ID                     int64   `json:"id"`
	LocalIP                string  `json:"localIp"`
	RemoteURL              *string `json:"remoteUrl"`
	DeleteAfterHitnrun     bool    `json:"deleteAfterHitnrun"`
	DeleteAfterHitnrunCron string  `json:"deleteAfterHitnrunCron"`
	DownloadTarget         string  `json:"downloadTarget"`
	LocalURL               string  `json:"localUrl"`
	HasTorboxAPIKey        bool    `json:"hasTorboxApiKey"`
	// TorboxCleanup tunes the cleanup of the TorBox account. It applies when
	// the target is TorBox and DeleteAfterHitnrun is on.
	TorboxCleanup TorboxCleanup `json:"torboxCleanup"`
}

// TorboxCleanup are the periods of the TorBox cleanup. The 24 hour minimum
// age and "nCore lists the torrent as done" are not settings: they protect
// against a hit and run.
type TorboxCleanup struct {
	// FilmKeepHours: a film past its hit'n'run is deleted once nobody
	// requested it for this long.
	FilmKeepHours int `json:"filmKeepHours"`
	// SeriesKeepDays: a series past its hit'n'run is deleted once nobody
	// requested any episode for this long.
	SeriesKeepDays int `json:"seriesKeepDays"`
	// QueueKeepHours: a queued torrent nobody requested for this long is
	// removed from the queue.
	QueueKeepHours int `json:"queueKeepHours"`
	// StopSeedingSeries stops seeding a series past its hit'n'run, which
	// frees its TorBox slot and keeps its files.
	StopSeedingSeries bool `json:"stopSeedingSeries"`
}

// Limits of the TorboxCleanup periods.
const (
	// MinFilmKeepHours is longer than a film with its breaks: the addon only
	// sees when a film starts, not that it is still playing.
	MinFilmKeepHours           = 6
	MinKeepHours, MaxKeepHours = 1, 720
	MinKeepDays, MaxKeepDays   = 1, 365
)

// DefaultTorboxCleanup is what the database holds until it is changed.
var DefaultTorboxCleanup = TorboxCleanup{FilmKeepHours: 12, SeriesKeepDays: 14, QueueKeepHours: 24, StopSeedingSeries: true}

// Validate checks the periods against their ranges.
func (c TorboxCleanup) Validate() error {
	for _, f := range []struct {
		name      string
		v, lo, hi int
	}{
		{"filmKeepHours", c.FilmKeepHours, MinFilmKeepHours, MaxKeepHours},
		{"seriesKeepDays", c.SeriesKeepDays, MinKeepDays, MaxKeepDays},
		{"queueKeepHours", c.QueueKeepHours, MinKeepHours, MaxKeepHours},
	} {
		if f.v < f.lo || f.v > f.hi {
			return bad("Invalid TorBox cleanup setting torboxCleanup.%s: it must be a whole number from %d to %d.", f.name, f.lo, f.hi)
		}
	}
	return nil
}

// LocalURL builds the local HTTPS URL for an IP, e.g.
// https://192-168-1-10.<hostname>:3443.
func LocalURL(ip string, httpsPort int, hostname string) string {
	u := "https://" + strings.ReplaceAll(ip, ".", "-") + "." + hostname
	if httpsPort != 443 {
		u += fmt.Sprintf(":%d", httpsPort)
	}
	return u
}

type DeleteAfterHitnrun struct {
	Enabled bool   `json:"enabled"`
	Cron    string `json:"cron"`
}

type UpdateRequest struct {
	LocalIP            string             `json:"localIp"`
	RemoteURL          string             `json:"remoteUrl"`
	DeleteAfterHitnrun DeleteAfterHitnrun `json:"deleteAfterHitnrun"`
	DownloadTarget     string             `json:"downloadTarget"`
	// TorboxAPIKey is trimmed by Validate. Empty means "no new key".
	TorboxAPIKey string `json:"torboxApiKey"`
	// TorboxCleanup is required, with every field, like the other settings.
	TorboxCleanup TorboxCleanup `json:"torboxCleanup"`
}

type SetupRequest struct {
	UpdateRequest
	Admin user.NewUser `json:"admin"`
}

func bad(format string, args ...any) error {
	return httpx.Errorf(http.StatusBadRequest, format, args...)
}

// Validate checks the request and trims the TorBox key.
func (r *UpdateRequest) Validate() error {
	r.TorboxAPIKey = strings.TrimSpace(r.TorboxAPIKey)
	if a, err := netip.ParseAddr(r.LocalIP); err != nil || !a.Is4() {
		return bad("Invalid IPv4 address")
	}
	if r.RemoteURL != "" {
		u, err := url.Parse(r.RemoteURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return bad("Invalid URL")
		}
	}
	if r.DeleteAfterHitnrun.Enabled {
		if !ValidCron(r.DeleteAfterHitnrun.Cron) {
			return bad("Invalid cron expression")
		}
	}
	if r.DownloadTarget != TargetLocal && r.DownloadTarget != TargetTorbox {
		return bad("Invalid download target")
	}
	return r.TorboxCleanup.Validate()
}

// Validate checks the config fields, then the admin user. A TorBox target
// needs a key on setup.
func (r *SetupRequest) Validate() error {
	if err := r.UpdateRequest.Validate(); err != nil {
		return err
	}
	if err := r.Admin.Validate(); err != nil {
		return err
	}
	if r.DownloadTarget == TargetTorbox && r.TorboxAPIKey == "" {
		return bad("TorBox API key is required.")
	}
	return nil
}
