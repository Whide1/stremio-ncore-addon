package ncore

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
)

// detailsVersion names the store's subdirectory. Change it when the file
// format or the torrent parser changes.
const detailsVersion = "v1"

// detailsMaxAge is how long a file may sit unchanged before the startup
// prune drops it.
const detailsMaxAge = 90 * 24 * time.Hour

var idRe = regexp.MustCompile(`^[0-9]{1,20}$`)

// validID reports whether id is safe to use as a file name.
func validID(id string) bool { return idRe.MatchString(id) }

// detailsStore keeps the parsed details (info hash, name, files) of nCore
// torrents on disk, one JSON file per nCore ID. They never change for an
// ID. It holds no raw .torrent and no download URL: both carry the user's
// passkey. A nil store does nothing.
type detailsStore struct{ dir string }

// newDetailsStore returns a store under dir, or nil when dir is empty.
func newDetailsStore(dir string) *detailsStore {
	if dir == "" {
		return nil
	}
	return &detailsStore{dir: filepath.Join(dir, detailsVersion)}
}

// get returns the stored details. A missing, unreadable, corrupt or
// incomplete file is a miss.
func (s *detailsStore) get(id string) (*torrentfile.Details, bool) {
	if s == nil || !validID(id) {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return nil, false
	}
	var d torrentfile.Details
	if json.Unmarshal(b, &d) != nil || d.InfoHash == "" || len(d.Files) == 0 {
		return nil, false
	}
	return &d, true
}

// put writes the details through a temporary file and a rename. An ID that
// is not numeric, or details with a name or path that is not valid UTF-8,
// are not stored (and are no error).
func (s *detailsStore) put(id string, d *torrentfile.Details) error {
	if s == nil || !validID(id) {
		return nil
	}
	// json.Marshal swaps invalid UTF-8 for U+FFFD, so a stored name would
	// no longer equal the engine's path.
	if !validUTF8(d) {
		return nil
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, id+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(s.dir, id+".json"))
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

func validUTF8(d *torrentfile.Details) bool {
	if !utf8.ValidString(d.Name) {
		return false
	}
	for _, f := range d.Files {
		if !utf8.ValidString(f.Name) || !utf8.ValidString(f.Path) {
			return false
		}
	}
	return true
}

// prune removes the files last modified before cutoff.
func (s *detailsStore) prune(cutoff time.Time) {
	if s == nil {
		return
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil || fi.IsDir() || !fi.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Failed to remove an old torrent details file", "error", err)
		}
	}
}

// DownloadTorrent fetches the .torrent at a download URL and, when the URL
// names an nCore ID, overwrites the stored details of that ID with the fresh
// ones, so a replaced .torrent corrects the next search's list. A failed
// write is only a warning.
func (c *Client) DownloadTorrent(ctx context.Context, rawURL string) ([]byte, *torrentfile.Details, error) {
	b, d, err := c.Torrents.Download(ctx, rawURL)
	if err != nil {
		return nil, nil, err
	}
	if u, perr := url.Parse(rawURL); perr == nil {
		if id := u.Query().Get("id"); validID(id) {
			if err := c.details.put(id, d); err != nil {
				slog.WarnContext(ctx, "Failed to store torrent details", "ncore_id", id, "error", err)
			}
		}
	}
	return b, d, nil
}

// UseDetailsDir keeps parsed torrent details under dir (see detailsStore)
// and drops the files older than 90 days in the background. An empty dir
// turns the store off.
func (c *Client) UseDetailsDir(dir string) {
	c.details = newDetailsStore(dir)
	if s := c.details; s != nil {
		go s.prune(time.Now().Add(-detailsMaxAge))
	}
}
