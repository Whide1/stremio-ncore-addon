// Package ncore holds the nCore client and torrent model.
package ncore

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
	"github.com/Whide1/stremio-ncore-addon/server/internal/videoname"
)

const SourceName = "ncore"

type Category string

// SearchResult is one entry of nCore's JSON search response. Numeric
// fields stay strings, as nCore sends them.
type SearchResult struct {
	TorrentID   string   `json:"torrent_id"`
	Category    Category `json:"category"`
	ReleaseName string   `json:"release_name"`
	DetailsURL  string   `json:"details_url"`
	DownloadURL string   `json:"download_url"`
	Freeleech   bool     `json:"freeleech"`
	IMDBID      string   `json:"imdb_id"`
	IMDBRating  string   `json:"imdb_rating"`
	Size        string   `json:"size"`
	Type        string   `json:"type"`
	Leechers    string   `json:"leechers"`
	Seeders     string   `json:"seeders"`
}

type Torrent struct {
	SourceID    string
	Name        string
	InfoHash    string
	ReleaseName string
	Category    Category
	Seeders     int
	Files       []torrentfile.File
	// IsSpeculated is true when the torrent might not belong to the
	// searched movie or show.
	IsSpeculated bool
}

func NewTorrent(r SearchResult, d *torrentfile.Details) *Torrent {
	seeders, _ := jsParseInt(r.Seeders)
	return &Torrent{
		SourceID:    r.TorrentID,
		Name:        d.Name,
		InfoHash:    d.InfoHash,
		ReleaseName: r.ReleaseName,
		Category:    r.Category,
		Seeders:     seeders,
		Files:       d.Files,
	}
}

var hungarian = []Category{"xvid_hun", "dvd_hun", "dvd9_hun", "hd_hun", "xvidser_hun", "dvdser_hun", "hdser_hun"}

func (t *Torrent) Language() user.Language {
	if slices.Contains(hungarian, t.Category) {
		return user.LanguageHU
	}
	return user.LanguageEN
}

func (t *Torrent) FallbackResolution() videoname.Resolution {
	switch t.Category {
	case "xvid", "xvid_hun", "xvidser", "xvidser_hun":
		return videoname.R480P
	}
	return videoname.R720P
}

func (t *Torrent) FileResolution(fileName string) videoname.Resolution {
	if r, ok := videoname.ParseResolution(fileName); ok {
		return r
	}
	return t.FallbackResolution()
}

func (t *Torrent) label() string {
	switch t.Category {
	case "xvid", "xvid_hun", "xvidser", "xvidser_hun":
		return "SD"
	case "dvd", "dvd_hun", "dvdser", "dvdser_hun":
		return "DVD"
	case "dvd9", "dvd9_hun":
		return "DVD9"
	case "hd", "hd_hun", "hdser", "hdser_hun":
		return "HD"
	}
	return "undefined"
}

func (t *Torrent) DisplayResolution(r videoname.Resolution) string {
	return t.label() + " (" + string(r) + ")"
}

// playable reports whether path is a supported media file that is not a sample.
func playable(path string) bool {
	return media.IsSupported(path) && !strings.Contains(strings.ToLower(path), "sample")
}

// IsPack reports whether the torrent has more than one playable file.
func (t *Torrent) IsPack() bool {
	n := 0
	for _, f := range t.Files {
		if playable(f.Path) {
			n++
		}
	}
	return n > 1
}

// SearchedFile returns the index of the file to play. Movies, and series
// requests without season or episode, get the largest file (first on ties).
func (t *Torrent) SearchedFile(typ media.Type, season, episode string) (int, bool) {
	if len(t.Files) == 0 {
		return 0, false
	}
	if typ == media.Movie || season == "" || episode == "" {
		best := 0
		for i, f := range t.Files {
			if f.Length > t.Files[best].Length {
				best = i
			}
		}
		return best, true
	}
	s, okS := jsParseInt(season)
	e, okE := jsParseInt(episode)
	if !okS || !okE {
		return 0, false
	}
	for i, f := range t.Files {
		if !playable(f.Path) {
			continue
		}
		p := videoname.ParseSeason(f.Name)
		if p == nil || !slices.Contains(p.Seasons, s) {
			continue
		}
		if p.FullSeason || slices.Contains(p.EpisodeNumbers, float64(e)) {
			return i, true
		}
	}
	return 0, false
}

// jsParseInt mimics JS parseInt(s, 10): optional whitespace and sign, then
// leading digits; anything else is NaN (ok=false).
func jsParseInt(s string) (int, bool) {
	s = strings.TrimLeft(s, " \t\n\r\f\v")
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start {
		return 0, false
	}
	n, err := strconv.Atoi(s[:i])
	return n, err == nil
}
