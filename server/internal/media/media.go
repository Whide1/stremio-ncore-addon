// Package media holds stream types and supported media file extensions.
package media

import "regexp"

type Type string

const (
	Movie  Type = "movie"
	Series Type = "series"
)

// Valid reports whether t is a known stream type.
func (t Type) Valid() bool { return t == Movie || t == Series }

var supportedRe = regexp.MustCompile(`(?i)\.(mkv|avi|mp4|wmv|vp8|mov|mpg|m3u8|webm|flac|mp3|wav|wma|aac|ogg)$`)

// IsSupported reports whether path has a supported media extension.
func IsSupported(path string) bool { return supportedRe.MatchString(path) }
