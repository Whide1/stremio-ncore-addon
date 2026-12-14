package torrentstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// unnecessaryAfter is how long after its latest view a torrent may be deleted.
const unnecessaryAfter = 2 * time.Hour

// Unnecessary is a torrent that may be deleted.
type Unnecessary struct {
	InfoHash string `json:"infoHash"`
	Name     string `json:"name"`
}

// DeleteFailure is a torrent DeleteUnnecessary could not delete.
type DeleteFailure struct {
	Torrent Unnecessary `json:"torrent"`
	Error   struct {
		Message string `json:"message"`
	} `json:"error"`
}

// DeleteResult is the outcome of DeleteUnnecessary.
type DeleteResult struct {
	Deleted []Unnecessary   `json:"deleted"`
	Failed  []DeleteFailure `json:"failed"`
}

// Unnecessary lists the stored torrents nobody viewed within the last two
// hours (or ever) that nCore does not require seeding and that are not being
// streamed (no open engine reader). The last rule is not in TS: a player
// keeps one range request open for a whole film, so its only view can be
// older than two hours while it plays.
func (s *Store) Unnecessary(ctx context.Context) ([]Unnecessary, error) {
	seedRequired, err := s.Ncore.SeedRequiredInfoHashes(ctx)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().UnixMilli() - unnecessaryAfter.Milliseconds()
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.info_hash, t.name
		FROM torrents t
		LEFT JOIN users_torrents ut ON t.info_hash = ut.torrent_info_hash
		GROUP BY t.info_hash
		HAVING max(ut.updated_at) IS NULL OR max(ut.updated_at) <= ?`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("listing unnecessary torrents: %w", err)
	}
	defer rows.Close()
	out := []Unnecessary{}
	for rows.Next() {
		var u Unnecessary
		if err := rows.Scan(&u.InfoHash, &u.Name); err != nil {
			return nil, fmt.Errorf("reading unnecessary torrents: %w", err)
		}
		if !slices.Contains(seedRequired, u.InfoHash) && !s.Engine.InUse(u.InfoHash) {
			out = append(out, u)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading unnecessary torrents: %w", err)
	}
	return out, nil
}

// DeleteUnnecessary deletes every Unnecessary torrent, reporting each
// success and failure.
func (s *Store) DeleteUnnecessary(ctx context.Context) (DeleteResult, error) {
	res := DeleteResult{Deleted: []Unnecessary{}, Failed: []DeleteFailure{}}
	list, err := s.Unnecessary(ctx)
	if err != nil {
		return res, err
	}
	if s.afterList != nil {
		s.afterList()
	}
	for _, u := range list {
		label := u.Name
		if label == "" {
			label = u.InfoHash
		}
		// The list may be stale by now: skip a torrent viewed or opened
		// for streaming since.
		if busy, err := s.inUseSince(ctx, u.InfoHash); err != nil || busy {
			if err != nil {
				slog.Warn(`Skipping unnecessary torrent: "`+label+`"`, "error", err)
			} else {
				slog.Info(`Skipping unnecessary torrent in use: "` + label + `"`)
			}
			continue
		}
		if err := s.Delete(ctx, u.InfoHash); err != nil {
			slog.Error(`Failed to delete unnecessary torrent: "`+label+`"`, "error", err, "cause", errors.Unwrap(err))
			f := DeleteFailure{Torrent: u}
			f.Error.Message = err.Error()
			res.Failed = append(res.Failed, f)
			continue
		}
		slog.Info("Deleted unnecessary torrent: " + label)
		res.Deleted = append(res.Deleted, u)
	}
	return res, nil
}

// inUseSince reports whether the torrent is streamed now or was viewed within
// the last two hours.
func (s *Store) inUseSince(ctx context.Context, infoHash string) (bool, error) {
	if s.Engine.InUse(infoHash) {
		return true, nil
	}
	cutoff := s.now().UnixMilli() - unnecessaryAfter.Milliseconds()
	var recent bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users_torrents WHERE torrent_info_hash = ? AND updated_at > ?)`, infoHash, cutoff).Scan(&recent)
	if err != nil {
		return false, fmt.Errorf("checking recent views of %s: %w", infoHash, err)
	}
	return recent, nil
}

// deleteDir returns the directory (or single file) to delete for a torrent
// with the given '/'-separated file paths, relative to the downloads
// directory. It refuses anything that could resolve outside it.
func deleteDir(paths []string) (string, error) {
	dir, err := highestCommonDir(paths)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(dir, "/") || strings.ContainsRune(dir, 0) {
		return "", fmt.Errorf("refusing to delete %q: not a relative path", dir)
	}
	for _, seg := range strings.Split(dir, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("refusing to delete %q: unsafe path segment", dir)
		}
	}
	return dir, nil
}

// highestCommonDir ports getHighestCommonDir from the TS server's
// utils/files.ts, with '/' as the separator.
func highestCommonDir(paths []string) (string, error) {
	if len(paths) == 0 {
		return "", errors.New("No file paths provided, cannot determine highest common directory")
	}
	if len(paths) == 1 {
		return paths[0], nil
	}
	split := make([][]string, len(paths))
	minLen := -1
	for i, p := range paths {
		for _, seg := range strings.Split(p, "/") {
			if seg != "" {
				split[i] = append(split[i], seg)
			}
		}
		if minLen < 0 || len(split[i]) < minLen {
			minLen = len(split[i])
		}
	}
	var common []string
	for i := 0; i < minLen; i++ {
		seg := split[0][i]
		same := true
		for _, parts := range split {
			if parts[i] != seg {
				same = false
				break
			}
		}
		if !same {
			break
		}
		common = append(common, seg)
	}
	if len(common) == 0 {
		js, _ := json.MarshalIndent(paths, "", "  ")
		return "", fmt.Errorf("No common directory found. Paths provided: \n %s", js)
	}
	prefix := ""
	if strings.HasPrefix(paths[0], "/") {
		prefix = "/"
	}
	return prefix + strings.Join(common, "/"), nil
}
