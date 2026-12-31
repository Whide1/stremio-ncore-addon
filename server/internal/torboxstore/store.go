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

// Result is where Ensure found or put a torrent. The zero Result means it is
// not on the TorBox account.
type Result struct {
	// Torrent is the active torrent, nil when it is queued or missing.
	Torrent *torbox.Torrent
	// QueuedID is the queue entry of a torrent that waits for a free slot,
	// else 0. It is not a torrent id.
	QueuedID int64
}

// Missing reports that the torrent is not on the TorBox account.
func (r Result) Missing() bool { return r.Torrent == nil && r.QueuedID == 0 }

// torrentID is the id for the mapping row: 0 until TorBox starts the torrent.
func (r Result) torrentID() int64 {
	if r.Torrent == nil {
		return 0
	}
	return r.Torrent.ID
}

// Store manages the torrents added to TorBox.
type Store struct {
	DB     *sql.DB
	Torbox *torbox.Client
	Config *config.Store
	Ncore  torrentstore.NcoreSource
	// Now defaults to time.Now. The cleanup and the row times use it.
	Now func() time.Time

	// Hitnrun is nCore's hit'n'run page, for the cleanup.
	Hitnrun HitnrunSource

	// cleanMu serialises everything that stops or deletes torrents, and
	// guards idHash and idFailed.
	cleanMu sync.Mutex
	// idHash remembers the info hash of each nCore id looked up, "" when nCore
	// no longer has the torrent, so that each is fetched once per process.
	idHash map[string]string
	// idFailed counts the failed lookups of the other ids.
	idFailed map[string]int
	// beforeStep is a test seam: it runs before the guard of each cleanup step.
	beforeStep func(key string)

	lostMu sync.Mutex
	// lost holds the queued torrents that are on the account no more, by info
	// hash (lowercase), since the first run that missed them.
	lost map[string]sighting

	mu sync.Mutex
	// pending holds the running Ensures, shared by concurrent callers so a
	// torrent is uploaded once.
	pending map[ensureKey]*ensureCall
}

// ensureKey keeps lookups and uploads apart: a caller that may upload must not
// end up with the "missing" of a lookup.
type ensureKey struct {
	infoHash    string
	allowUpload bool
}

type ensureCall struct {
	done chan struct{}
	res  Result
	err  error
}

func (s *Store) nowFn() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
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

// Ensure returns where the torrent infoHash is on TorBox. When TorBox does not
// have it and allowUpload is set, it first uploads the .torrent of nCore
// torrent sourceID, so the result is then never Missing. Without allowUpload it
// only looks. Concurrent calls for the same hash and allowUpload share one run.
func (s *Store) Ensure(ctx context.Context, infoHash, sourceID string, allowUpload bool) (Result, error) {
	infoHash = strings.ToLower(infoHash)
	k := ensureKey{infoHash, allowUpload}
	s.mu.Lock()
	if s.pending == nil {
		s.pending = map[ensureKey]*ensureCall{}
	}
	c, joined := s.pending[k]
	if !joined {
		c = &ensureCall{done: make(chan struct{})}
		s.pending[k] = c
		go func() {
			// Runs last: whatever happens, the callers get a result and
			// later calls start afresh.
			defer func() {
				if r := recover(); r != nil {
					c.res, c.err = Result{}, fmt.Errorf("internal error: %v", r)
					slog.ErrorContext(ctx, "Getting torrent onto TorBox panicked", "info_hash", infoHash, "error", c.err)
				}
				s.mu.Lock()
				delete(s.pending, k)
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
			c.res, c.err = s.resolve(rctx, infoHash, sourceID, allowUpload)
			span.Set(telemetry.Bool("queued", c.res.QueuedID != 0))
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
		return Result{}, ctx.Err()
	}
	if c.err != nil {
		return Result{}, c.err
	}
	res := c.res
	if res.Torrent != nil {
		// Each caller gets its own copy: the handler must not share state.
		t := *res.Torrent
		t.Files = slices.Clone(t.Files)
		res.Torrent = &t
	}
	return res, nil
}

// owner is torbox_torrents.added_by_addon.
type owner int

const (
	// foreign: the torrent was on the account already.
	foreign owner = iota
	// ours: the addon added the torrent. Only such torrents are ever stopped or
	// deleted.
	ours
	// unsettled: a row of a release that did not tell the two apart.
	unsettled
)

// adoptedBefore is how much older than its row a torrent may be on TorBox and
// still be the addon's. The old release wrote the row right after the upload,
// so this only has to cover a slow upload and clocks that differ.
const adoptedBefore = 10 * time.Minute

// ownerByTime settles an unsettled row, written at rowCreated (ms), by TorBox's
// created_at of its torrent or queue entry. That release also wrote rows for
// torrents that were on the account already: those are older than their row.
// Without a time to tell, the torrent is not the addon's.
func ownerByTime(rowCreated int64, onTorbox time.Time) owner {
	if rowCreated <= 0 || onTorbox.IsZero() || onTorbox.UnixMilli() < rowCreated-adoptedBefore.Milliseconds() {
		return foreign
	}
	return ours
}

// settleOwner stores what ownerByTime found, unless the row changed since it was
// read.
func (s *Store) settleOwner(ctx context.Context, infoHash string, id, created int64, o owner) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET added_by_addon = ?
		WHERE info_hash = ? AND torbox_id = ? AND CAST(created_at AS INTEGER) = ? AND added_by_addon = ?`,
		o, infoHash, id, created, unsettled); err != nil {
		return fmt.Errorf("storing who added %s to TorBox: %w", infoHash, err)
	}
	return nil
}

// mapping is the torbox_torrents row of an info hash.
type mapping struct {
	exists bool
	// id is the TorBox torrent id, 0 while it is not known (queued).
	id int64
	// created is created_at in ms.
	created int64
	owner   owner
	// paused: its seeding was stopped to make room.
	paused bool
}

// stays reports whether the row needs no change after res was found. A queue
// entry says nothing about a stopped copy: the row and its pause stay until the
// entry is a torrent with an id.
func (m mapping) stays(res Result) bool {
	return res.torrentID() == m.id || m.paused && res.Torrent == nil
}

func (s *Store) readMapping(ctx context.Context, infoHash string) (mapping, error) {
	m := mapping{exists: true}
	err := s.DB.QueryRowContext(ctx, `SELECT torbox_id, CAST(created_at AS INTEGER), added_by_addon, seed_paused_at IS NOT NULL
		FROM torbox_torrents WHERE info_hash = ?`, infoHash).Scan(&m.id, &m.created, &m.owner, &m.paused)
	if errors.Is(err, sql.ErrNoRows) {
		return mapping{}, nil
	}
	if err != nil {
		return mapping{}, fmt.Errorf("reading TorBox mapping of %s: %w", infoHash, err)
	}
	return m, nil
}

func (s *Store) resolve(ctx context.Context, infoHash, sourceID string, allowUpload bool) (Result, error) {
	key, err := s.APIKey(ctx)
	if err != nil {
		return Result{}, err
	}

	// A row says that the addon may manage the torrent, or that it was found on
	// the account (see owner). Its id is 0 while TorBox has not
	// told the real one, because the torrent was queued.
	m, err := s.readMapping(ctx, infoHash)
	if err != nil {
		return Result{}, err
	}
	if m.id > 0 {
		t, err := s.Torbox.GetTorrent(ctx, key, m.id)
		if err != nil {
			return Result{}, err
		}
		if t != nil {
			return Result{Torrent: t}, nil
		}
	}

	// Before any upload, so a torrent somebody else put on the account is
	// never taken for the addon's own.
	res, err := s.find(ctx, key, infoHash)
	if err != nil {
		return Result{}, err
	}
	if !res.Missing() {
		switch {
		case m.exists:
			s.sighted(infoHash)
			if !m.stays(res) {
				// Before the row's time is set to now. A row with an id is about a
				// copy that is gone, whose owner no longer matters.
				if m.owner == unsettled && m.id == 0 {
					if err := s.settleOwner(ctx, infoHash, m.id, m.created, ownerByTime(m.created, res.Torrent.CreatedAt)); err != nil {
						return Result{}, err
					}
				}
				if err := s.relink(ctx, infoHash, m.id, m.created, res.torrentID()); err != nil {
					return Result{}, err
				}
			}
		case allowUpload:
			// Played, but not the addon's: remembered as such. A lookup writes
			// nothing.
			if err := s.rememberForeign(ctx, infoHash, res.torrentID()); err != nil {
				return Result{}, err
			}
		}
		return res, nil
	}
	if !allowUpload {
		return Result{}, nil
	}
	if m.id > 0 {
		slog.InfoContext(ctx, fmt.Sprintf("TorBox torrent %d for %s no longer exists, re-uploading", m.id, infoHash))
	}
	telemetry.SpanFrom(ctx).Set(telemetry.Bool("uploaded", true))
	return s.upload(ctx, key, infoHash, sourceID, m)
}

// find looks infoHash up among the account's active torrents and in its queue,
// both at once. An odd answer of either is an error, never "not there".
func (s *Store) find(ctx context.Context, key, infoHash string) (Result, error) {
	var (
		wg      sync.WaitGroup
		all     []torbox.Torrent
		queued  []torbox.Queued
		errList error
		errQ    error
	)
	wg.Go(func() { all, errList = s.Torbox.ListAll(ctx, key) })
	wg.Go(func() { queued, errQ = s.Torbox.ListQueued(ctx, key) })
	wg.Wait()
	if err := cmp.Or(errList, errQ); err != nil {
		return Result{}, err
	}
	for _, t := range all {
		if strings.EqualFold(t.Hash, infoHash) {
			t := t
			return Result{Torrent: &t}, nil
		}
	}
	for _, q := range queued {
		if strings.EqualFold(q.Hash, infoHash) {
			return Result{QueuedID: q.ID}, nil
		}
	}
	return Result{}, nil
}

var numericRe = regexp.MustCompile(`^[0-9]+$`)

// nullableNcoreID is the nCore id as stored: NULL unless it is a number. The
// id decides which hit'n'run row allows a delete, and a play request's id is
// only the caller's word: store it only once the .torrent's hash matched.
func nullableNcoreID(id string) any {
	if numericRe.MatchString(id) {
		return id
	}
	return nil
}

// rememberForeign records a torrent that was already on the account as not
// added by the addon. A row that exists is left as it is.
func (s *Store) rememberForeign(ctx context.Context, infoHash string, id int64) error {
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO torbox_torrents (info_hash, torbox_id, created_at, added_by_addon)
		VALUES (?, ?, ?, 0) ON CONFLICT (info_hash) DO NOTHING`, infoHash, id, s.nowFn().UnixMilli()); err != nil {
		return fmt.Errorf("storing TorBox mapping of %s: %w", infoHash, err)
	}
	return nil
}

// keepPauseOf keeps a pause only if it is of the torrent with the given TorBox
// id (three arguments): another id is a new copy, which was never stopped.
const keepPauseOf = `seed_paused_at = CASE WHEN seed_paused_id = ? THEN seed_paused_at END,
			seed_paused_for = CASE WHEN seed_paused_id = ? THEN seed_paused_for END,
			seed_paused_id = CASE WHEN seed_paused_id = ? THEN seed_paused_id END`

// relink points a row at the copy of the torrent that is on the account now,
// under another id than the row's (oldID, created). A row without an id is of a
// queued torrent that TorBox has started: it keeps its owner. A row with an id
// is about a copy that is gone, so somebody else added this one and the addon
// gives it up. Either way it is a new torrent: its age counts from now, and
// nothing is known about its seeding. A row that changed since it was read is
// left alone.
func (s *Store) relink(ctx context.Context, infoHash string, oldID, created, id int64) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET torbox_id = ?, created_at = ?, seed_done_at = NULL,
			`+keepPauseOf+`,
			added_by_addon = CASE WHEN torbox_id = 0 THEN added_by_addon ELSE 0 END
		WHERE info_hash = ? AND torbox_id = ? AND CAST(created_at AS INTEGER) = ?`,
		id, s.nowFn().UnixMilli(), id, id, id, infoHash, oldID, created); err != nil {
		return fmt.Errorf("storing TorBox mapping of %s: %w", infoHash, err)
	}
	return nil
}

// claim records, before the upload, that the addon is adding infoHash, so that
// an upload whose answer is lost still counts as the addon's. It resets what
// belonged to an earlier copy of the torrent on TorBox, except its pause: the
// copy may be there after all, and then it must still be resumed.
func (s *Store) claim(ctx context.Context, infoHash, sourceID string) error {
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO torbox_torrents (info_hash, torbox_id, created_at, ncore_id, added_by_addon)
		VALUES (?, 0, ?, ?, 1)
		ON CONFLICT (info_hash) DO UPDATE SET torbox_id = 0, created_at = excluded.created_at, seed_done_at = NULL,
			added_by_addon = 1, ncore_id = COALESCE(excluded.ncore_id, ncore_id)`,
		infoHash, s.nowFn().UnixMilli(), nullableNcoreID(sourceID)); err != nil {
		return fmt.Errorf("storing TorBox mapping of %s: %w", infoHash, err)
	}
	return nil
}

// unclaim undoes claim: the torrent is known not to be on the account because of
// this upload.
func (s *Store) unclaim(ctx context.Context, infoHash string, prev mapping) error {
	var err error
	if prev.exists {
		_, err = s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET torbox_id = ?, created_at = ?, added_by_addon = ? WHERE info_hash = ? AND torbox_id = 0`,
			prev.id, prev.created, prev.owner, infoHash)
	} else {
		_, err = s.DB.ExecContext(ctx, `DELETE FROM torbox_torrents WHERE info_hash = ? AND torbox_id = 0`, infoHash)
	}
	if err != nil {
		return fmt.Errorf("undoing the TorBox mapping of %s: %w", infoHash, err)
	}
	return nil
}

// setTorboxID stores the TorBox id of the row. A pause of another copy is over.
func (s *Store) setTorboxID(ctx context.Context, infoHash string, id int64) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET torbox_id = ?, `+keepPauseOf+` WHERE info_hash = ?`,
		id, id, id, id, infoHash); err != nil {
		return fmt.Errorf("storing TorBox mapping of %s: %w", infoHash, err)
	}
	return nil
}

// uploaded stores the id that TorBox gave for an upload. The id of the row from
// before means that TorBox had the torrent all along: the row is about it again,
// and its owner is who it was.
func (s *Store) uploaded(ctx context.Context, infoHash string, prev mapping, id int64) error {
	if id == prev.id {
		return s.unclaim(ctx, infoHash, prev)
	}
	return s.setTorboxID(ctx, infoHash, id)
}

// upload adds the nCore torrent to TorBox. prev is the row from before. When
// TorBox says it already has the torrent, that one is returned and it is
// not the addon's, unless it is the one of the row, which the lookups missed, or
// can be an earlier upload whose id never arrived.
func (s *Store) upload(ctx context.Context, key, infoHash, sourceID string, prev mapping) (Result, error) {
	url, err := s.Ncore.TorrentURLByID(ctx, sourceID)
	if err != nil {
		return Result{}, err
	}
	file, details, err := s.Ncore.Download(ctx, url)
	if err != nil {
		return Result{}, err
	}
	if !strings.EqualFold(details.InfoHash, infoHash) {
		return Result{}, fmt.Errorf("nCore torrent %s has info hash %s, expected %s", sourceID, details.InfoHash, infoHash)
	}
	// Before the upload: whatever happens to the answer, TorBox may have it.
	if err := s.claim(ctx, infoHash, sourceID); err != nil {
		return Result{}, err
	}
	created, err := s.Torbox.CreateTorrent(ctx, key, file, details.Name)
	if err != nil {
		if !torbox.IsDuplicate(err) {
			if torbox.Refused(err) {
				if undoErr := s.unclaim(ctx, infoHash, prev); undoErr != nil {
					slog.WarnContext(ctx, "Could not undo a refused upload", "info_hash", infoHash, "error", undoErr)
				}
			}
			return Result{}, err
		}
		// The row is again about what it was before, whatever the lookup says. An old
		// row that cannot tell who added the torrent is not the addon's.
		if prev.id == 0 && prev.owner == unsettled {
			prev.owner = foreign
		}
		if err := s.unclaim(ctx, infoHash, prev); err != nil {
			return Result{}, err
		}
		res, findErr := s.find(ctx, key, infoHash)
		if findErr != nil {
			return Result{}, findErr
		}
		if res.Missing() {
			return Result{}, err
		}
		slog.InfoContext(ctx, fmt.Sprintf("Torrent %s already exists on TorBox (%d, queue entry %d)", infoHash, res.torrentID(), res.QueuedID))
		switch {
		case !prev.exists: // somebody else added it in the meantime
			return res, s.rememberForeign(ctx, infoHash, res.torrentID())
		case prev.stays(res): // the lookups before the upload missed it
			return res, nil
		}
		return res, s.relink(ctx, infoHash, prev.id, prev.created, res.torrentID())
	}

	if created.TorrentID > 0 {
		// Stored before anything else can fail: from here on TorBox has it.
		if err := s.uploaded(ctx, infoHash, prev, created.TorrentID); err != nil {
			return Result{}, err
		}
		slog.InfoContext(ctx, fmt.Sprintf("Added torrent \"%s\" to TorBox (%d)", details.Name, created.TorrentID))
		t, err := s.Torbox.GetTorrent(ctx, key, created.TorrentID)
		if err != nil {
			return Result{}, err
		}
		if t == nil {
			return Result{}, httpx.Errorf(http.StatusBadGateway, "TorBox torrent %d for %s could not be found", created.TorrentID, infoHash)
		}
		return Result{Torrent: t}, nil
	}

	slog.InfoContext(ctx, fmt.Sprintf("TorBox queued torrent \"%s\": no free slot", details.Name))
	if created.QueuedID > 0 {
		return Result{QueuedID: created.QueuedID}, nil
	}
	res, err := s.find(ctx, key, infoHash)
	if err != nil {
		return Result{}, err
	}
	if res.Missing() {
		return Result{}, httpx.Errorf(http.StatusBadGateway, "TorBox accepted %s, but it is neither active nor queued", infoHash)
	}
	if res.Torrent != nil { // started in the meantime
		return res, s.uploaded(ctx, infoHash, prev, res.Torrent.ID)
	}
	return res, nil
}

// SetLastVideo records the video (IMDb id, with :season:episode for a series)
// that was last played from the torrent, and that it was played now. The
// cleanup tells films from series by it. An empty id keeps the stored one.
func (s *Store) SetLastVideo(ctx context.Context, infoHash, videoID string) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET last_video_id = COALESCE(NULLIF(?, ''), last_video_id), last_played_at = ? WHERE info_hash = ?`,
		videoID, s.nowFn().UnixMilli(), strings.ToLower(infoHash)); err != nil {
		return fmt.Errorf("storing the last played video of %s: %w", infoHash, err)
	}
	return nil
}

// failedState matches the download states of a torrent TorBox gave up on.
var failedState = regexp.MustCompile(`(?i)^(failed|error)`)

// Stats lists the TorBox torrents the addon added, queued ones included, shaped
// like the local torrents' stats (getStoreStats): most recently added first, no
// viewers. Torrents that were already on the account are not listed: the addon
// does not manage them.
func (s *Store) Stats(ctx context.Context) ([]torrentstore.Summary, error) {
	rows, err := s.loadRows(ctx)
	if err != nil {
		return nil, err
	}
	out := []torrentstore.Summary{}
	if len(rows) == 0 {
		return out, nil
	}
	key, err := s.APIKey(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.Torbox.ListAll(ctx, key)
	if err != nil {
		return nil, err
	}
	queued, err := s.Torbox.ListQueued(ctx, key)
	if err != nil {
		return nil, err
	}
	views, err := s.lastViews(ctx)
	if err != nil {
		return nil, err
	}
	rows = s.settleOwners(ctx, rows, all, queued)
	slices.SortStableFunc(rows, func(a, b cleanupRow) int { return cmp.Compare(b.created, a.created) })
	for _, r := range rows {
		sum := torrentstore.Summary{
			InfoHash: r.key,
			Files:    []torrentstore.FileSummary{},
			Viewers:  []torrentstore.Viewer{},
			Source:   "torbox",
		}
		if t, ok := r.active(all); ok {
			var size int64
			for _, f := range t.Files {
				size += f.Size
			}
			progress := t.Progress
			if t.DownloadFinished {
				progress = 1
			}
			sum.Name, sum.Size, sum.Progress = t.Name, size, progress
			sum.Downloaded = int64(math.Round(float64(size) * progress))
			for _, f := range t.Files {
				sum.Files = append(sum.Files, torrentstore.FileSummary{Name: f.ShortName, Path: f.Name, Size: f.Size, Progress: progress})
			}
			switch {
			case failedState.MatchString(t.DownloadState):
				sum.State = "failed"
			case !t.DownloadFinished:
				sum.State = "downloading"
			case t.Active:
				sum.State = "seeding"
			case r.pause.of(t):
				sum.State = "paused"
			default:
				sum.State = "finished"
			}
		} else if q, ok := r.queued(queued); ok {
			sum.Name, sum.State = q.Name, "queued"
		} else {
			continue // gone from TorBox, or somebody else's copy
		}
		s.sighted(r.key)
		if r.lastVideo.Valid {
			sum.LastVideoID = r.lastVideo.String
		}
		// A view from before the torrent was added belongs to an earlier copy.
		if at := max(views[r.key], r.lastPlayed.Int64); at >= r.created && r.created > 0 {
			sum.LastPlayedAt = at
		}
		out = append(out, sum)
	}
	return out, nil
}
