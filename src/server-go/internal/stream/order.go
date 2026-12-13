// Package stream builds Stremio streams from nCore torrents.
package stream

import (
	"slices"
	"sort"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

// Order returns the torrents sorted by descending score (stable): +3 when the
// torrent language is the preferred one, +2 when the searched file's
// resolution is preferred. The input slice is not modified.
func Order(ts []*ncore.Torrent, lang user.Language, res []user.Resolution, t media.Type, season, episode string) []*ncore.Torrent {
	type rated struct {
		t     *ncore.Torrent
		score int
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
		rs[i] = rated{tr, score}
	}
	sort.SliceStable(rs, func(a, b int) bool { return rs[a].score > rs[b].score })
	out := make([]*ncore.Torrent, len(rs))
	for i, r := range rs {
		out[i] = r.t
	}
	return out
}
