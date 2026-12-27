package stream

import (
	"strings"

	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
	"github.com/Whide1/stremio-ncore-addon/server/internal/videoname"
)

type BehaviorHints struct {
	Filename    string `json:"filename"`
	BingeGroup  string `json:"bingeGroup"`
	VideoSize   int64  `json:"videoSize"`
	NotWebReady bool   `json:"notWebReady"`
}

type Stream struct {
	InfoHash      string        `json:"infoHash,omitempty"`
	FileIdx       *int          `json:"fileIdx,omitempty"`
	URL           string        `json:"url"`
	Description   string        `json:"description"`
	Name          string        `json:"name"`
	BehaviorHints BehaviorHints `json:"behaviorHints"`
}

type FromTorrentInput struct {
	Torrent *ncore.Torrent
	// FileIndex is the index of the file to play in Torrent.Files.
	FileIndex               int
	Token, AddonURL, IMDbID string
	Type                    media.Type
	IsRecommended           bool
	PreferredLanguage       user.Language
	// Torbox is nil in local mode, else whether TorBox has the torrent cached.
	Torbox *bool
}

// FromTorrent builds the Stremio stream for one file of a torrent.
func FromTorrent(in FromTorrentInput) Stream {
	t := in.Torrent
	file := t.Files[in.FileIndex]
	status := ""
	if in.Torbox != nil {
		status = "uncached"
		if *in.Torbox {
			status = "cached"
		}
	}
	desc := Description(DescriptionInput{
		DisplayLanguage: in.PreferredLanguage,
		TorrentLanguage: t.Language(),
		IsRecommended:   in.IsRecommended,
		IsSpeculated:    t.IsSpeculated,
		FileName:        file.Name,
		FileSize:        file.Length,
		Resolution:      t.DisplayResolution(t.FileResolution(file.Name)),
		Seeders:         t.Seeders,
		TorboxStatus:    status,
	})
	// Fixed key order, like URLSearchParams.append in the TS server.
	query := "type=" + formEscape(string(in.Type)) +
		"&imdbId=" + formEscape(in.IMDbID) +
		"&torrentSourceId=" + formEscape(t.SourceID) +
		"&infoHash=" + formEscape(t.InfoHash) +
		"&filePath=" + formEscape(file.Path)

	s := Stream{
		URL:         in.AddonURL + "/api/auth/" + in.Token + "/stream?" + query,
		Description: desc,
		Name:        "stremio-ncore-addon",
		BehaviorHints: BehaviorHints{
			Filename:    file.Name,
			BingeGroup:  bingeGroup(t, file, in.Type),
			VideoSize:   file.Length,
			NotWebReady: true,
		},
	}
	if in.Torbox == nil {
		idx := in.FileIndex
		s.InfoHash, s.FileIdx = t.InfoHash, &idx
	} else if *in.Torbox {
		s.Name = "stremio-ncore-addon ⚡"
	}
	return s
}

// bingeGroup is what Stremio compares to auto-play the next episode.
// Single-episode torrents share a group per language and resolution, so
// auto-play carries over between them. Every other torrent has its own group:
// a pack, so the next episode stays in it; a file with several episodes, which
// would play from its start; and a speculated one, which may be another show.
// The type is checked because ParseSeason reads a movie's year as an episode.
func bingeGroup(t *ncore.Torrent, file torrentfile.File, typ media.Type) string {
	base := "stremio-ncore-addon/" + ncore.SourceName + "/"
	p := videoname.ParseSeason(file.Name)
	if typ != media.Series || t.IsPack() || t.IsSpeculated || p == nil || p.FullSeason || len(p.EpisodeNumbers) != 1 {
		return base + t.SourceID
	}
	return base + string(t.Language()) + "/" + strings.ToLower(string(t.FileResolution(file.Name)))
}

// formEscape encodes like JS URLSearchParams: alphanumerics and *-._ stay,
// space is +, everything else is %XX with uppercase hex.
func formEscape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '*', c == '-', c == '.', c == '_':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}
