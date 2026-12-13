// Package torrentstore owns the local torrents: their database rows, the
// torrent engine and the nCore lookups that feed it. It mirrors the TS
// server's TorrentStore and torrent.utils.
package torrentstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentengine"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentfile"
)

// addTimeout bounds a shared add (nCore lookup, download, insert, engine add),
// which runs detached from the callers' contexts so that one caller giving up
// does not fail the others.
const addTimeout = 2 * time.Minute

// NcoreSource is what the store needs from nCore.
type NcoreSource interface {
	TorrentURLByID(ctx context.Context, id string) (string, error)
	SeedRequiredInfoHashes(ctx context.Context) ([]string, error)
	Download(ctx context.Context, url string) ([]byte, *torrentfile.Details, error)
}

// NewNcoreSource adapts the process's shared nCore client; Download goes
// through its Torrents fetcher.
func NewNcoreSource(c *ncore.Client) NcoreSource { return ncoreSource{c} }

type ncoreSource struct{ *ncore.Client }

func (n ncoreSource) Download(ctx context.Context, url string) ([]byte, *torrentfile.Details, error) {
	return n.Torrents.Download(ctx, url)
}

// Store manages the local torrents.
type Store struct {
	DB           *sql.DB
	Engine       *torrentengine.Engine
	Ncore        NcoreSource
	DownloadsDir string
	// Now defaults to time.Now.
	Now func() time.Time

	mu sync.Mutex
	// pending holds the add or delete running for an info hash. At most one
	// operation runs per hash: adds are shared by concurrent GetOrAdd calls,
	// a delete excludes adds and other deletes.
	pending map[string]*addCall

	// Test seams, nil in production.
	afterDrop        func()             // Delete, between Engine.Drop and removing the files
	removeAll        func(string) error // Delete; os.RemoveAll when nil
	afterList        func()             // DeleteUnnecessary, after listing
	waitingForDelete func()             // GetOrAdd, before it waits for a Delete
}

type addCall struct {
	done     chan struct{}
	deleting bool // a Delete, not an add
	t        *torrentengine.Torrent
	err      error
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// GetOrAdd returns the torrent with the given info hash, recording that
// userID viewed it. A torrent not in the engine is added exactly once across
// concurrent callers: its URL is looked up on nCore, the .torrent is
// downloaded, the torrents row (empty bitfield) and the user's view are
// inserted in one transaction, and the torrent is added to the engine.
func (s *Store) GetOrAdd(ctx context.Context, userID int64, imdbID string, t media.Type, sourceID, infoHash string) (*torrentengine.Torrent, error) {
	infoHash = strings.ToLower(infoHash)
	if tor, ok := s.Engine.Get(infoHash); ok {
		if err := s.RecordView(ctx, userID, infoHash); err != nil {
			return nil, err
		}
		return tor, nil
	}

	var (
		c      *addCall
		joined bool
	)
	for {
		s.mu.Lock()
		if s.pending == nil {
			s.pending = map[string]*addCall{}
		}
		c, joined = s.pending[infoHash]
		if joined && c.deleting {
			// Wait for the delete, then start over: the torrent is gone
			// from the engine and the rows, so a fresh add follows.
			s.mu.Unlock()
			if s.waitingForDelete != nil {
				s.waitingForDelete()
			}
			select {
			case <-c.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if tor, ok := s.Engine.Get(infoHash); ok {
				if err := s.RecordView(ctx, userID, infoHash); err != nil {
					return nil, err
				}
				return tor, nil
			}
			continue
		}
		if !joined {
			c = &addCall{done: make(chan struct{})}
			s.pending[infoHash] = c
			go func() {
				// Runs last: whatever happens, the callers get a result
				// and later calls start afresh.
				defer func() {
					if r := recover(); r != nil {
						c.t, c.err = nil, fmt.Errorf("internal error: %v", r)
						slog.Error("Adding torrent panicked", "info_hash", infoHash, "error", c.err)
					}
					s.mu.Lock()
					delete(s.pending, infoHash)
					s.mu.Unlock()
					close(c.done)
				}()
				actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), addTimeout)
				defer cancel()
				c.t, c.err = s.add(actx, userID, imdbID, t, sourceID, infoHash)
			}()
		}
		s.mu.Unlock()
		break
	}

	select {
	case <-c.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if c.err != nil {
		return nil, c.err
	}
	if joined {
		// The add recorded the starting caller's view only.
		if err := s.RecordView(ctx, userID, infoHash); err != nil {
			return nil, err
		}
	}
	return c.t, nil
}

// add runs the shared part of GetOrAdd and records userID's view.
func (s *Store) add(ctx context.Context, userID int64, imdbID string, t media.Type, sourceID, infoHash string) (*torrentengine.Torrent, error) {
	if tor, ok := s.Engine.Get(infoHash); ok { // finished just before we registered
		return tor, s.RecordView(ctx, userID, infoHash)
	}

	// A row without an engine torrent (a failed load or engine add) is
	// re-added from the row instead of being downloaded and inserted again.
	var torrentFile, bitfield []byte
	err := s.DB.QueryRowContext(ctx, `SELECT torrent_file, bitfield FROM torrents WHERE info_hash = ?`, infoHash).Scan(&torrentFile, &bitfield)
	switch {
	case err == nil:
		if err := s.RecordView(ctx, userID, infoHash); err != nil {
			return nil, err
		}
		return s.Engine.Add(ctx, torrentFile, torrentengine.Bitfield(bitfield))
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}

	url, err := s.Ncore.TorrentURLByID(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	torrentFile, details, err := s.Ncore.Download(ctx, url)
	if err != nil {
		return nil, err
	}
	if details.InfoHash != infoHash {
		return nil, fmt.Errorf("nCore torrent %s has info hash %s, expected %s", sourceID, details.InfoHash, infoHash)
	}
	if err := s.insertNew(ctx, userID, imdbID, t, details, torrentFile); err != nil {
		return nil, err
	}
	return s.Engine.Add(ctx, torrentFile, nil)
}

// insertNew mirrors insertNewTorrent: the row and the user's view in one
// transaction.
func (s *Store) insertNew(ctx context.Context, userID int64, imdbID string, t media.Type, d *torrentfile.Details, torrentFile []byte) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO torrents (info_hash, type, name, bitfield, torrent_file, imdb_id) VALUES (?, ?, ?, ?, ?, ?)`,
		d.InfoHash, string(t), d.Name, []byte{}, torrentFile, imdbID); err != nil {
		return fmt.Errorf("inserting torrent %s: %w", d.InfoHash, err)
	}
	if err := recordView(ctx, tx, userID, d.InfoHash); err != nil {
		return err
	}
	return tx.Commit()
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func recordView(ctx context.Context, db execer, userID int64, infoHash string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO users_torrents (user_id, torrent_info_hash) VALUES (?, ?)
		ON CONFLICT (user_id, torrent_info_hash) DO UPDATE SET updated_at = unixepoch('subsec') * 1000`,
		userID, infoHash)
	if err != nil {
		return fmt.Errorf("recording view of %s: %w", infoHash, err)
	}
	return nil
}

// RecordView records that userID watched the torrent: a new users_torrents
// row, or a refreshed updated_at.
func (s *Store) RecordView(ctx context.Context, userID int64, infoHash string) error {
	return recordView(ctx, s.DB, userID, infoHash)
}

// FileSizes maps each file path of the torrent to its size, from the engine
// when the torrent is there and otherwise from the .torrent downloaded from
// nCore (nothing is stored or added).
func (s *Store) FileSizes(ctx context.Context, infoHash, sourceID string) (map[string]int64, error) {
	sizes := map[string]int64{}
	if tor, ok := s.Engine.Get(strings.ToLower(infoHash)); ok {
		for _, f := range tor.Files() {
			sizes[f.Path()] = f.Length()
		}
		return sizes, nil
	}
	url, err := s.Ncore.TorrentURLByID(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	_, details, err := s.Ncore.Download(ctx, url)
	if err != nil {
		return nil, err
	}
	for _, f := range details.Files {
		sizes[f.Path] = f.Length
	}
	return sizes, nil
}

// LoadExisting adds every stored torrent to the engine with its stored
// bitfield. A torrent that fails to load is logged and skipped.
func (s *Store) LoadExisting(ctx context.Context) error {
	type row struct {
		infoHash, name        string
		torrentFile, bitfield []byte
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT info_hash, name, torrent_file, bitfield FROM torrents`)
	if err != nil {
		return fmt.Errorf("listing torrents: %w", err)
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.infoHash, &r.name, &r.torrentFile, &r.bitfield); err != nil {
			rows.Close()
			return fmt.Errorf("reading torrents: %w", err)
		}
		all = append(all, r)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading torrents: %w", err)
	}

	for _, r := range all {
		slog.Info("Loading existing torrent", "name", r.name)
		if _, err := s.Engine.Add(ctx, r.torrentFile, torrentengine.Bitfield(r.bitfield)); err != nil {
			slog.Error("Failed to load existing torrent", "name", r.name, "info_hash", r.infoHash, "error", err)
			continue
		}
		slog.Info("Successfully loaded existing torrent", "name", r.name)
	}
	return nil
}

// SaveBitfield stores a torrent's verified pieces; it is the engine's
// OnBitfield callback.
func (s *Store) SaveBitfield(infoHash string, bf torrentengine.Bitfield) {
	b := []byte(bf)
	if b == nil {
		b = []byte{}
	}
	if _, err := s.DB.Exec(`UPDATE torrents SET bitfield = ? WHERE info_hash = ?`, b, infoHash); err != nil {
		slog.Warn("Failed to save torrent bitfield", "info_hash", infoHash, "error", err)
	}
}

// Delete removes the torrent's files (the highest common directory of its
// file paths under DownloadsDir; nothing when that path does not exist),
// drops it from the engine and deletes its row. Views are kept, like TS.
func (s *Store) Delete(ctx context.Context, infoHash string) error {
	infoHash = strings.ToLower(infoHash)
	if err := s.delete(ctx, infoHash); err != nil {
		return httpx.Internal(`Failed to delete torrent: "`+infoHash+`"`, err)
	}
	return nil
}

// delete runs exclusively for its info hash: it waits for a running add or
// delete, and GetOrAdd calls arriving meanwhile wait for it, so nothing can
// re-add the torrent from its row while the files and the row go away.
func (s *Store) delete(ctx context.Context, infoHash string) error {
	var c *addCall
	for {
		s.mu.Lock()
		if s.pending == nil {
			s.pending = map[string]*addCall{}
		}
		busy := s.pending[infoHash]
		if busy == nil {
			c = &addCall{done: make(chan struct{}), deleting: true}
			s.pending[infoHash] = c
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()
		select {
		case <-busy.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() {
		s.mu.Lock()
		delete(s.pending, infoHash)
		s.mu.Unlock()
		close(c.done)
	}()

	var paths []string
	var torrentFile []byte
	err := s.DB.QueryRowContext(ctx, `SELECT torrent_file FROM torrents WHERE info_hash = ?`, infoHash).Scan(&torrentFile)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if len(torrentFile) > 0 {
		d, err := torrentfile.Parse(torrentFile)
		if err != nil {
			return fmt.Errorf("parsing stored torrent file: %w", err)
		}
		for _, f := range d.Files {
			paths = append(paths, f.Path)
		}
	} else if tor, ok := s.Engine.Get(infoHash); ok {
		for _, f := range tor.Files() {
			paths = append(paths, f.Path())
		}
	}
	dir, err := deleteDir(paths)
	if err != nil {
		return err
	}
	full := filepath.Join(s.DownloadsDir, filepath.FromSlash(dir))
	// anacrolix creates files on first write only, so a torrent that never
	// got data has nothing on disk: drop it and delete its row anyway. Other
	// errors are checked before touching the engine so they leave
	// everything in place.
	onDisk := true
	if _, err := os.Lstat(full); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		onDisk = false
	}
	s.Engine.Drop(infoHash)
	if s.afterDrop != nil {
		s.afterDrop()
	}
	if onDisk {
		removeAll := s.removeAll
		if removeAll == nil {
			removeAll = os.RemoveAll
		}
		if err := removeAll(full); err != nil {
			// The torrent is out of the engine but its row stays: the next
			// boot re-adds it, and a later Delete retries.
			slog.Error("Failed to remove torrent files after dropping it", "info_hash", infoHash, "error", err)
			return err
		}
	}
	// The files are gone: remove the row even if the caller gave up.
	_, err = s.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM torrents WHERE info_hash = ?`, infoHash)
	return err
}
