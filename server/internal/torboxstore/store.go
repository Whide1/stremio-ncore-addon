// Package torboxstore maps info hashes to the torrents the addon added to
// TorBox (the torbox_torrents table), uploads torrents from nCore on demand
// and lists them for the admin page. It mirrors torbox.store.ts.
package torboxstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

// ensureTimeout bounds a shared Ensure (nCore lookup and download, TorBox
// upload and lookups), which runs detached from the callers' contexts so that
// one caller giving up does not fail the others.
const ensureTimeout = 2 * time.Minute

// duplicateDownload matches TorBox's ways of saying the torrent is already
// on the account.
var duplicateDownload = regexp.MustCompile(`(?i)exist|duplicate`)

// Store manages the torrents added to TorBox.
type Store struct {
	DB     *sql.DB
	Torbox *torbox.Client
	Config *config.Store
	Ncore  torrentstore.NcoreSource

	mu sync.Mutex
	// pending holds the Ensure running for an info hash, shared by
	// concurrent callers so a torrent is uploaded once.
	pending map[string]*ensureCall
}

type ensureCall struct {
	done chan struct{}
	t    *torbox.Torrent
	err  error
}

// APIKey returns the stored TorBox key, or a 500 when none is configured.
// The key is secret: never log it or put it in a response.
func (s *Store) APIKey(ctx context.Context) (string, error) {
	key, err := s.Config.TorboxAPIKey(ctx)
	if err != nil {
		return "", err
	}
	if key == "" {
		return "", httpx.Errorf(http.StatusInternalServerError, "TorBox is selected but no API key is configured.")
	}
	return key, nil
}

// Ensure returns the TorBox torrent for infoHash, uploading the .torrent of
// nCore torrent sourceID first when TorBox does not have it (the mapping row
// is missing, or TorBox no longer knows the mapped id). Concurrent calls for
// the same hash share one run.
func (s *Store) Ensure(ctx context.Context, infoHash, sourceID string) (*torbox.Torrent, error) {
	infoHash = strings.ToLower(infoHash)
	s.mu.Lock()
	if s.pending == nil {
		s.pending = map[string]*ensureCall{}
	}
	c, joined := s.pending[infoHash]
	if !joined {
		c = &ensureCall{done: make(chan struct{})}
		s.pending[infoHash] = c
		go func() {
			// Runs last: whatever happens, the callers get a result and
			// later calls start afresh.
			defer func() {
				if r := recover(); r != nil {
					c.t, c.err = nil, fmt.Errorf("internal error: %v", r)
					slog.ErrorContext(ctx, "Getting torrent onto TorBox panicked", "info_hash", infoHash, "error", c.err)
				}
				s.mu.Lock()
				delete(s.pending, infoHash)
				s.mu.Unlock()
				close(c.done)
			}()
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ensureTimeout)
			defer cancel()
			// The span belongs to the trace of the call that started this run.
			start := time.Now()
			rctx, span := telemetry.Start(rctx, "torbox.ensure")
			defer span.End() // also when resolve panics
			span.Set(telemetry.Bool("uploaded", false))
			c.t, c.err = s.resolve(rctx, infoHash, sourceID)
			if c.err != nil {
				span.Fail()
			}
			telemetry.Torbox(time.Since(start), "ensure")
		}()
	}
	s.mu.Unlock()

	select {
	case <-c.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if c.err != nil {
		return nil, c.err
	}
	// Each caller gets its own copy: the handler must not share state.
	t := *c.t
	t.Files = slices.Clone(c.t.Files)
	return &t, nil
}

func (s *Store) resolve(ctx context.Context, infoHash, sourceID string) (*torbox.Torrent, error) {
	key, err := s.APIKey(ctx)
	if err != nil {
		return nil, err
	}

	var mapped int64
	err = s.DB.QueryRowContext(ctx, `SELECT torbox_id FROM torbox_torrents WHERE info_hash = ?`, infoHash).Scan(&mapped)
	switch {
	case err == nil:
		t, err := s.Torbox.GetTorrent(ctx, key, mapped)
		if err != nil {
			return nil, err
		}
		if t != nil {
			return t, nil
		}
		slog.InfoContext(ctx, fmt.Sprintf("TorBox torrent %d for %s no longer exists, re-uploading", mapped, infoHash))
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("reading TorBox mapping of %s: %w", infoHash, err)
	}

	telemetry.SpanFrom(ctx).Set(telemetry.Bool("uploaded", true))
	id, err := s.upload(ctx, key, infoHash, sourceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO torbox_torrents (info_hash, torbox_id) VALUES (?, ?)
		ON CONFLICT (info_hash) DO UPDATE SET torbox_id = excluded.torbox_id`, infoHash, id); err != nil {
		return nil, fmt.Errorf("storing TorBox mapping of %s: %w", infoHash, err)
	}

	t, err := s.Torbox.GetTorrent(ctx, key, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, httpx.Errorf(http.StatusBadGateway, "TorBox torrent %d for %s could not be found", id, infoHash)
	}
	return t, nil
}

// upload adds the nCore torrent to TorBox and returns its TorBox id. When
// TorBox says it already has it, the existing torrent's id is returned.
func (s *Store) upload(ctx context.Context, key, infoHash, sourceID string) (int64, error) {
	url, err := s.Ncore.TorrentURLByID(ctx, sourceID)
	if err != nil {
		return 0, err
	}
	file, details, err := s.Ncore.Download(ctx, url)
	if err != nil {
		return 0, err
	}
	if !strings.EqualFold(details.InfoHash, infoHash) {
		return 0, fmt.Errorf("nCore torrent %s has info hash %s, expected %s", sourceID, details.InfoHash, infoHash)
	}
	id, _, err := s.Torbox.CreateTorrent(ctx, key, file, details.Name)
	if err == nil {
		slog.InfoContext(ctx, fmt.Sprintf("Added torrent \"%s\" to TorBox (%d)", details.Name, id))
		return id, nil
	}
	if !duplicateDownload.MatchString(err.Error()) {
		return 0, err
	}
	existing, findErr := s.Torbox.FindTorrentByHash(ctx, key, infoHash)
	if findErr != nil {
		return 0, findErr
	}
	if existing == nil {
		return 0, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("Torrent %s already exists on TorBox (%d)", infoHash, existing.ID))
	return existing.ID, nil
}

// Stats lists the TorBox torrents the addon added, shaped like the local
// torrents' stats (getStoreStats): most recently added first, no viewers.
func (s *Store) Stats(ctx context.Context) ([]torrentstore.Summary, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT info_hash, CAST(created_at AS INTEGER) FROM torbox_torrents`)
	if err != nil {
		return nil, fmt.Errorf("listing TorBox mappings: %w", err)
	}
	addedAt := map[string]int64{}
	for rows.Next() {
		var (
			hash string
			at   int64
		)
		if err := rows.Scan(&hash, &at); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading TorBox mappings: %w", err)
		}
		addedAt[strings.ToLower(hash)] = at
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading TorBox mappings: %w", err)
	}
	out := []torrentstore.Summary{}
	if len(addedAt) == 0 {
		return out, nil
	}

	key, err := s.APIKey(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.Torbox.ListTorrents(ctx, key)
	if err != nil {
		return nil, err
	}
	var ours []torbox.Torrent
	for _, t := range all {
		if _, ok := addedAt[t.Hash]; ok {
			ours = append(ours, t)
		}
	}
	slices.SortStableFunc(ours, func(a, b torbox.Torrent) int { return cmp.Compare(addedAt[b.Hash], addedAt[a.Hash]) })

	for _, t := range ours {
		var size int64
		for _, f := range t.Files {
			size += f.Size
		}
		progress := t.Progress
		if t.DownloadFinished {
			progress = 1
		}
		sum := torrentstore.Summary{
			InfoHash:   t.Hash,
			Name:       t.Name,
			Size:       size,
			Progress:   progress,
			Downloaded: int64(math.Round(float64(size) * progress)),
			Path:       "",
			Source:     "torbox",
			Files:      []torrentstore.FileSummary{},
			Viewers:    []torrentstore.Viewer{},
		}
		for _, f := range t.Files {
			sum.Files = append(sum.Files, torrentstore.FileSummary{Name: f.ShortName, Path: f.Name, Size: f.Size, Progress: progress})
		}
		out = append(out, sum)
	}
	return out, nil
}
