// Package config holds the addon configuration: model, store, validation and
// the /api/config handlers.
package config

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/robfig/cron/v3"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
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
		if _, err := cron.ParseStandard(r.DeleteAfterHitnrun.Cron); err != nil {
			return bad("Invalid cron expression")
		}
	}
	if r.DownloadTarget != TargetLocal && r.DownloadTarget != TargetTorbox {
		return bad("Invalid download target")
	}
	return nil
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
