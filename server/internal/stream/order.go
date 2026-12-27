// Package stream builds Stremio streams from nCore torrents.
package stream

import (
	"slices"
	"sort"
	"strings"

	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

// Order returns the torrents sorted by descending score (stable): +3 when the
// torrent language is the preferred one, +2 when the searched file's
// resolution is preferred. Among equal scores, torrents in available (the
// lowercased hashes TorBox can serve at once; nil in local mode) come first.
// The input slice is not modified.
func Order(ts []*ncore.Torrent, lang user.Language, res []user.Resolution, t media.Type, season, episode string, available map[string]bool) []*ncore.Torrent {
	type rated struct {
		t     *ncore.Torrent
		score int
		avail bool
	}
	rs := make([]rated, len(ts))
	for i, tr := range ts {
		score := 0
		if tr.Language() == lang {
			score += 3
		}
		if idx, ok := tr.SearchedFile(t, season, episode); ok {
			r := tr.FileResolution(tr.Files[idx].Name)
			if slices.Contains(res, user.Resolution(r)) {
				score += 2
			}
		}
		rs[i] = rated{tr, score, available[strings.ToLower(tr.InfoHash)]}
	}
	sort.SliceStable(rs, func(a, b int) bool {
		if rs[a].score != rs[b].score {
			return rs[a].score > rs[b].score
		}
		return rs[a].avail && !rs[b].avail
	})
	out := make([]*ncore.Torrent, len(rs))
	for i, r := range rs {
		out[i] = r.t
	}
	return out
}
