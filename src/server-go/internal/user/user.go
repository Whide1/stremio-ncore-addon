// Package user holds the user model, its SQLite store, passwords and tokens.
package user

import (
	"net/http"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

func (r Role) Valid() bool { return r == RoleAdmin || r == RoleUser }

type Language string

const (
	LanguageEN Language = "en"
	LanguageHU Language = "hu"
)

func (l Language) Valid() bool { return l == LanguageEN || l == LanguageHU }

type Resolution string

const (
	R360P  Resolution = "360P"
	R480P  Resolution = "480P"
	R540P  Resolution = "540P"
	R576P  Resolution = "576P"
	R720P  Resolution = "720P"
	R1080P Resolution = "1080P"
	R2160P Resolution = "2160P"
)

var Resolutions = []Resolution{R360P, R480P, R540P, R576P, R720P, R1080P, R2160P}

func (r Resolution) Valid() bool {
	for _, v := range Resolutions {
		if r == v {
			return true
		}
	}
	return false
}

// User is the API's user shape.
type User struct {
	ID                   int64        `json:"id"`
	Username             string       `json:"username"`
	Role                 Role         `json:"role"`
	PreferredLanguage    Language     `json:"preferredLanguage"`
	PreferredResolutions []Resolution `json:"preferredResolutions"`
	Token                string       `json:"token"`
}

type Profile struct {
	Username             string       `json:"username"`
	PreferredLanguage    Language     `json:"preferredLanguage"`
	PreferredResolutions []Resolution `json:"preferredResolutions"`
}

// Validate returns the first failing check as a 400 *httpx.Error.
func (p Profile) Validate() error {
	if p.Username == "" {
		return httpx.Errorf(http.StatusBadRequest, "Username is required")
	}
	if !p.PreferredLanguage.Valid() {
		return httpx.Errorf(http.StatusBadRequest, "Preferred language is required")
	}
	if len(p.PreferredResolutions) == 0 {
		return httpx.Errorf(http.StatusBadRequest, "At least one resolution is required")
	}
	for _, r := range p.PreferredResolutions {
		if !r.Valid() {
			return httpx.Errorf(http.StatusBadRequest, "Invalid resolution %q", string(r))
		}
	}
	return nil
}

type NewUser struct {
	Profile
	Password string `json:"password"`
}

func (n NewUser) Validate() error {
	if err := n.Profile.Validate(); err != nil {
		return err
	}
	if n.Password == "" {
		return httpx.Errorf(http.StatusBadRequest, "Password is required")
	}
	return nil
}
