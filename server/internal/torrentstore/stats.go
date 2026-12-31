package torrentstore

import (
	"context"
	"encoding/json"
	"fmt"
)

// Viewer is a user who watched a torrent; times are ms since the epoch.
type Viewer struct {
	UserID         int64  `json:"userId"`
	Username       string `json:"username"`
	FirstWatchedAt int64  `json:"firstWatchedAt"`
	LastWatchedAt  int64  `json:"lastWatchedAt"`
}

// FileSummary is a torrent file as the API returns it.
type FileSummary struct {
	Name     string  `json:"name"`
	Path     string  `json:"path"`
	Size     int64   `json:"size"`
	Progress float64 `json:"progress"`
}

// Summary is a torrent as the API returns it (TS TorrentSummaryWithViewers).
type Summary struct {
	InfoHash   string        `json:"infoHash"`
	Name       string        `json:"name"`
	Progress   float64       `json:"progress"`
	Size       int64         `json:"size"`
	Downloaded int64         `json:"downloaded"`
	Path       string        `json:"path"`
	Files      []FileSummary `json:"files"`
	Viewers    []Viewer      `json:"viewers"`
	Source     string        `json:"source,omitempty"`
	// The rest is for TorBox torrents only.
	// State is downloading, queued, seeding, paused, finished or failed. paused:
	// the addon stopped its seeding to make room and will resume it.
	State string `json:"state,omitempty"`
	// LastVideoID is the IMDb id last played, with :season:episode for a
	// series. LastPlayedAt (ms) is the latest request by anybody since the
	// torrent was added. Both are left out when unknown.
	LastVideoID  string `json:"lastVideoId,omitempty"`
	LastPlayedAt int64  `json:"lastPlayedAt,omitempty"`
}

// Stats lists the stored torrents present in the engine with their viewers,
// the most recently first-watched torrent first and each torrent's most
// recent viewer first.
func (s *Store) Stats(ctx context.Context) ([]Summary, error) {
	type row struct {
		infoHash string
		viewers  []Viewer
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.info_hash,
			coalesce(
				json_group_array(
					json_object(
						'userId', u.id,
						'username', u.username,
						'firstWatchedAt', CAST(ut.created_at AS INTEGER),
						'lastWatchedAt', CAST(ut.updated_at AS INTEGER)
					)
					ORDER BY ut.updated_at DESC
				) FILTER (WHERE u.id IS NOT NULL),
				json('[]')
			)
		FROM torrents t
		LEFT JOIN users_torrents ut ON t.info_hash = ut.torrent_info_hash
		LEFT JOIN users u ON ut.user_id = u.id
		GROUP BY t.info_hash
		ORDER BY min(ut.created_at) DESC`)
	if err != nil {
		return nil, fmt.Errorf("listing torrent viewers: %w", err)
	}
	var all []row
	for rows.Next() {
		var (
			r   row
			raw string
		)
		if err := rows.Scan(&r.infoHash, &raw); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading torrent viewers: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &r.viewers); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decoding torrent viewers: %w", err)
		}
		if r.viewers == nil {
			r.viewers = []Viewer{}
		}
		all = append(all, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading torrent viewers: %w", err)
	}

	out := []Summary{}
	for _, r := range all {
		tor, ok := s.Engine.Get(r.infoHash)
		if !ok {
			continue
		}
		sum := Summary{
			InfoHash:   tor.InfoHash(),
			Name:       tor.Name(),
			Progress:   tor.Progress(),
			Size:       tor.Length(),
			Downloaded: tor.BytesCompleted(),
			Path:       s.DownloadsDir,
			Files:      []FileSummary{},
			Viewers:    r.viewers,
		}
		for _, f := range tor.Files() {
			sum.Files = append(sum.Files, FileSummary{Name: f.Name(), Path: f.Path(), Size: f.Length(), Progress: f.Progress()})
		}
		out = append(out, sum)
	}
	return out, nil
}
