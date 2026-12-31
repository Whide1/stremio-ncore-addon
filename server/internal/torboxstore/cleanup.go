package torboxstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

// The cleanup frees TorBox slots and space, on a private-tracker account where
// a torrent removed too early is a hit and run. Every doubtful case keeps the
// torrent: an error, missing data, an unreadable date, an unknown id.
//
// What the owner can set is in config.TorboxCleanup. These do not belong
// there, because they protect against a hit and run.
const (
	// minAge is how old a torrent must be before it may count as done.
	minAge = 24 * time.Hour
	// maxLookups bounds the requests of one run for info hashes: the page can
	// list every torrent the account ever had. Later runs go on.
	maxLookups = 30
	// lostAfter is how far apart two runs must be that both miss a queued
	// torrent before its row is dropped.
	lostAfter = time.Hour
)

// HitnrunSource is what the cleanup needs from nCore. *ncore.Client
// implements it.
type HitnrunSource interface {
	// SeedStatus maps every nCore id on the hit'n'run page to whether it
	// still owes seeding. It fails when the page is not the hit'n'run page. A
	// run calls it once at most.
	SeedStatus(ctx context.Context) (map[string]bool, error)
	// InfoHashByID fetches the info hash of an nCore torrent. It is costly.
	InfoHashByID(ctx context.Context, id string) (string, error)
}

// kind tells what a planned step does.
type kind int

const (
	stopSeeding kind = iota
	deleteTorrent
	deleteQueued
)

// step is one thing the cleanup would do.
type step struct {
	kind kind
	// row is the torrent's row as it was read for the decision.
	row  cleanupRow
	name string
	// torrentID is the TorBox torrent id, or the queue id for deleteQueued.
	torrentID int64
	// active: the torrent holds a slot, so removing it frees one.
	active bool
	rule   string
	// added is when the torrent was added, in ms: the latest time that the row
	// or TorBox knows.
	added int64
}

type cleanupRow struct {
	hash, key            string // as stored, and lowercase
	torboxID             int64  // 0: the torrent was queued when last seen
	created              int64  // ms
	owner                owner
	ncoreID, lastVideo   sql.NullString
	seedDone, lastPlayed sql.NullInt64
	pause                pause
}

// active finds the row's torrent among the account's active ones. A torrent
// with the same info hash under another id is not the row's: that one is gone,
// and somebody else added this copy. A row without an id takes any.
func (r cleanupRow) active(all []torbox.Torrent) (torbox.Torrent, bool) {
	i := slices.IndexFunc(all, func(t torbox.Torrent) bool {
		return t.Hash == r.key && (r.torboxID == 0 || r.torboxID == t.ID)
	})
	if i < 0 {
		return torbox.Torrent{}, false
	}
	return all[i], true
}

// queued finds the row's entry in the queue. A row with an id was active once,
// so an entry with its info hash is not the row's.
func (r cleanupRow) queued(all []torbox.Queued) (torbox.Queued, bool) {
	i := slices.IndexFunc(all, func(q torbox.Queued) bool { return q.Hash == r.key && r.torboxID == 0 })
	if i < 0 {
		return torbox.Queued{}, false
	}
	return all[i], true
}

// loadRows reads the rows of the torrents that are the addon's or may be:
// settleOwners tells which.
func (s *Store) loadRows(ctx context.Context) ([]cleanupRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT info_hash, torbox_id, CAST(created_at AS INTEGER), added_by_addon, ncore_id, last_video_id, seed_done_at, last_played_at,
			seed_paused_at, seed_paused_for, seed_paused_id
		FROM torbox_torrents WHERE added_by_addon != ? ORDER BY created_at, info_hash`, foreign)
	if err != nil {
		return nil, fmt.Errorf("listing the torrents the addon added to TorBox: %w", err)
	}
	defer rows.Close()
	var out []cleanupRow
	for rows.Next() {
		var r cleanupRow
		if err := rows.Scan(&r.hash, &r.torboxID, &r.created, &r.owner, &r.ncoreID, &r.lastVideo, &r.seedDone, &r.lastPlayed,
			&r.pause.at, &r.pause.madeFor, &r.pause.id); err != nil {
			return nil, fmt.Errorf("reading the torrents the addon added to TorBox: %w", err)
		}
		r.key = strings.ToLower(r.hash)
		out = append(out, r)
	}
	return out, rows.Err()
}

// settleOwners returns the rows of the addon's own torrents. It settles, for
// good, who added the torrents of older rows that are on the account now. A row
// whose torrent is not there stays unsettled, and is left out like a foreign
// one. Nothing may be listed, stopped or deleted for a row it leaves out.
func (s *Store) settleOwners(ctx context.Context, rows []cleanupRow, torrents []torbox.Torrent, queued []torbox.Queued) []cleanupRow {
	out := make([]cleanupRow, 0, len(rows))
	for _, r := range rows {
		if r.owner == unsettled {
			var at time.Time
			if t, ok := r.active(torrents); ok {
				at = t.CreatedAt
			} else if q, ok := r.queued(queued); ok {
				at = q.CreatedAt
			} else {
				continue
			}
			r.owner = ownerByTime(r.created, at)
			if err := s.settleOwner(ctx, r.hash, r.torboxID, r.created, r.owner); err != nil {
				slog.WarnContext(ctx, "Leaving a TorBox torrent alone", "error", err)
				continue
			}
		}
		if r.owner == ours {
			out = append(out, r)
		}
	}
	return out
}

// sighting is a queued torrent that was in neither of TorBox's lists.
type sighting struct {
	at      time.Time // of the first run that missed it
	created int64     // the row's created_at then
}

// sighted forgets that a torrent was missing.
func (s *Store) sighted(infoHash string) {
	s.lostMu.Lock()
	defer s.lostMu.Unlock()
	delete(s.lost, infoHash)
}

// noteMissing remembers which queued torrents (rows without an id) are in
// neither list now, and forgets all others. It returns those that were missing
// lostAfter ago as well, with no sighting, request or new upload in between:
// somebody removed them. Their rows must go, because a row without an id takes
// any copy of the torrent for the addon's own, also one added by hand later.
func (s *Store) noteMissing(missing []cleanupRow, views map[string]int64) []cleanupRow {
	s.lostMu.Lock()
	defer s.lostMu.Unlock()
	now := s.nowFn()
	next := map[string]sighting{}
	var gone []cleanupRow
	for _, r := range missing {
		first, ok := s.lost[r.key]
		if !ok || first.created != r.created || max(views[r.key], r.lastPlayed.Int64) >= first.at.UnixMilli() {
			first = sighting{at: now, created: r.created}
		}
		next[r.key] = first
		if now.Sub(first.at) >= lostAfter {
			gone = append(gone, r)
		}
	}
	s.lost = next
	return gone
}

// forgetLost drops the row of a torrent that noteMissing returned, unless the
// torrent was seen, requested or uploaded again since.
func (s *Store) forgetLost(ctx context.Context, r cleanupRow) {
	view, err := s.lastView(ctx, r.key)
	if err != nil {
		slog.WarnContext(ctx, "Keeping the row of a TorBox torrent that is gone", "error", err)
		return
	}
	s.lostMu.Lock()
	first, ok := s.lost[r.key]
	s.lostMu.Unlock()
	if !ok || first.created != r.created || view >= first.at.UnixMilli() {
		return
	}
	slog.InfoContext(ctx, "A queued TorBox torrent is gone; the addon forgets it", "info_hash", r.key)
	if r.pause.at.Valid {
		// Only the new upload is gone. The row is again about the copy that was
		// stopped; resumeSeeding finds out what became of that one.
		if err := s.relink(ctx, r.hash, r.torboxID, r.created, r.pause.id.Int64); err != nil {
			slog.WarnContext(ctx, "Could not keep the row of a paused TorBox torrent", "error", err)
		}
	} else {
		s.forget(ctx, r)
	}
	s.sighted(r.key)
}

// lastViews maps each info hash (lowercase) to the time of its latest request
// by any user, in ms.
func (s *Store) lastViews(ctx context.Context) (map[string]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT lower(torrent_info_hash), CAST(max(updated_at) AS INTEGER) FROM users_torrents GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("reading the views of TorBox torrents: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var key string
		var at int64
		if err := rows.Scan(&key, &at); err != nil {
			return nil, fmt.Errorf("reading the views of TorBox torrents: %w", err)
		}
		out[key] = at
	}
	return out, rows.Err()
}

// lastView is lastViews for one torrent.
func (s *Store) lastView(ctx context.Context, key string) (int64, error) {
	var at sql.NullInt64
	if err := s.DB.QueryRowContext(ctx, `SELECT CAST(max(updated_at) AS INTEGER) FROM users_torrents WHERE lower(torrent_info_hash) = ?`, key).Scan(&at); err != nil {
		return 0, fmt.Errorf("reading the views of %s: %w", key, err)
	}
	return at.Int64, nil
}

var filmIDRe = regexp.MustCompile(`^tt[0-9]+$`)

// isFilm reports whether the last played video was a film. An unknown or odd
// id counts as a series, the rule that keeps more.
func isFilm(lastVideo sql.NullString) bool {
	return lastVideo.Valid && filmIDRe.MatchString(lastVideo.String)
}

func hours(n int) time.Duration { return time.Duration(n) * time.Hour }
func days(n int) time.Duration  { return time.Duration(n) * 24 * time.Hour }

// idleSince is the time, in ms, nobody has requested the torrent since: the
// latest of the time it was added (a view of an earlier copy does not count),
// its last view, and its last play, which stays when the user is deleted.
func (r cleanupRow) idleSince(added, lastView int64) int64 {
	return max(added, lastView, r.lastPlayed.Int64)
}

// nowMs is the clock for comparisons with stored times.
func (s *Store) nowMs() int64 { return s.nowFn().UnixMilli() }

// since is how long ago ms was.
func (s *Store) since(ms int64) time.Duration {
	return time.Duration(s.nowMs()-ms) * time.Millisecond
}

// decision is what a run would do. Nothing of it has happened yet.
type decision struct {
	// relinks are rows whose torrent is on the account under another id.
	relinks []relinkRow
	// done are rows that nCore lists as seeded enough for the first time;
	// owing are rows stored as done that nCore lists as owing after all.
	done, owing []cleanupRow
	// lost are rows of queued torrents that somebody removed from TorBox.
	lost  []cleanupRow
	steps []step
	// pageErr: the hit'n'run page was needed and could not be read, so steps
	// has only queue entries.
	pageErr error
}

type relinkRow struct {
	row cleanupRow
	id  int64
}

// checked is a finished torrent of the addon that is old enough to be done.
type checked struct {
	row cleanupRow
	// step is what to do with it once it is known to be done; nil for nothing.
	step *step
}

// plan works out what the cleanup would do now, without changing TorBox or
// the rows (except for nCore ids it had to look up, and who added the torrents
// of older rows). It reads nCore's page at most once, and only when a torrent
// has no stored answer yet or is about to be stopped or deleted. s.cleanMu must
// be held.
func (s *Store) plan(ctx context.Context, key string, cfg config.TorboxCleanup) (decision, error) {
	var d decision
	rows, err := s.loadRows(ctx)
	if err != nil {
		return d, err
	}
	if len(rows) == 0 {
		return d, nil
	}
	torrents, err := s.Torbox.ListAll(ctx, key)
	if err != nil {
		return d, err
	}
	queued, err := s.Torbox.ListQueued(ctx, key)
	if err != nil {
		return d, err
	}
	views, err := s.lastViews(ctx)
	if err != nil {
		return d, err
	}

	var missing []cleanupRow
	for _, r := range rows {
		_, active := r.active(torrents)
		_, waits := r.queued(queued)
		if r.torboxID == 0 && !active && !waits {
			missing = append(missing, r)
		}
	}
	d.lost = s.noteMissing(missing, views)
	rows = s.settleOwners(ctx, rows, torrents, queued)

	var cands []checked
	askNcore := false
	for _, r := range rows {
		t, ok := r.active(torrents)
		if !ok {
			// The addon's copy is gone. Is there another one?
			if i := slices.IndexFunc(torrents, func(t torbox.Torrent) bool { return t.Hash == r.key }); i >= 0 {
				d.relinks = append(d.relinks, relinkRow{r, torrents[i].ID})
			}
			continue
		}
		if r.torboxID == 0 {
			// TorBox started it since the last look: its age counts from now.
			d.relinks = append(d.relinks, relinkRow{r, t.ID})
			continue
		}
		if !t.DownloadFinished {
			continue
		}
		added, ok := addedAt(r, t)
		if !ok {
			slog.WarnContext(ctx, "Keeping TorBox torrent: its time added is unreadable", "name", t.Name)
			continue
		}
		if s.since(added) < minAge {
			continue
		}
		c := checked{row: r, step: s.stepFor(r, t, cfg, added, views[r.key])}
		cands = append(cands, c)
		askNcore = askNcore || c.step != nil || !r.seedDone.Valid
	}

	if askNcore {
		if err := s.askNcore(ctx, cands, &d); err != nil {
			d.pageErr = err
		}
	}

	for _, r := range rows {
		q, ok := r.queued(queued)
		if !ok {
			continue
		}
		if r.created <= 0 {
			slog.WarnContext(ctx, "Keeping queued TorBox torrent: its time added is unreadable", "name", q.Name)
			continue
		}
		added := r.created
		if !q.CreatedAt.IsZero() {
			added = max(added, q.CreatedAt.UnixMilli())
		}
		if s.since(r.idleSince(added, views[r.key])) < hours(cfg.QueueKeepHours) {
			continue
		}
		d.steps = append(d.steps, step{kind: deleteQueued, row: r, name: q.Name, torrentID: q.ID, added: added,
			rule: fmt.Sprintf("queued, not requested for %d hours", cfg.QueueKeepHours)})
	}
	return d, nil
}

// addedAt is when, in ms, the torrent t of the row r was added: the later of the
// two known times. It reports false when that cannot be told.
func addedAt(r cleanupRow, t torbox.Torrent) (int64, bool) {
	if r.created <= 0 || t.AddedUnreadable {
		return 0, false
	}
	if t.AddedAt.IsZero() {
		return r.created, true
	}
	return max(r.created, t.AddedAt.UnixMilli()), true
}

// stepFor is what to do with a torrent that is done seeding, or nil.
func (s *Store) stepFor(r cleanupRow, t torbox.Torrent, cfg config.TorboxCleanup, added, lastView int64) *step {
	st := &step{row: r, name: t.Name, torrentID: t.ID, active: t.Active, added: added}
	idle := s.since(r.idleSince(added, lastView))
	switch film := isFilm(r.lastVideo); {
	case film && idle >= hours(cfg.FilmKeepHours):
		st.kind = deleteTorrent
		st.rule = fmt.Sprintf("film past its hit'n'run, not requested for %d hours", cfg.FilmKeepHours)
	case !film && idle >= days(cfg.SeriesKeepDays):
		st.kind = deleteTorrent
		st.rule = fmt.Sprintf("series past its hit'n'run, not requested for %d days", cfg.SeriesKeepDays)
	case !film && cfg.StopSeedingSeries && t.Active:
		st.kind = stopSeeding
		st.rule = "series past its hit'n'run: stop seeding"
	default:
		return nil
	}
	return st
}

// askNcore reads the hit'n'run page and adds to d what it means for the
// torrents. Listed with "-": done. Listed as owing: not done, also when an
// earlier answer was stored. Not listed, or no known nCore id: the stored
// answer counts, because the page drops old torrents. It fails, and adds
// nothing, when the page cannot be read.
func (s *Store) askNcore(ctx context.Context, cands []checked, d *decision) error {
	if s.Hitnrun == nil {
		return errors.New("no nCore client for the hit'n'run page")
	}
	status, err := s.Hitnrun.SeedStatus(ctx)
	if err != nil {
		return err
	}
	ids := map[string]string{} // row key -> nCore id
	var missing []cleanupRow
	for _, c := range cands {
		if id := c.row.ncoreID; id.Valid && id.String != "" {
			ids[c.row.key] = id.String
		} else {
			missing = append(missing, c.row)
		}
	}
	if len(missing) > 0 {
		maps.Copy(ids, s.resolveNcoreIDs(ctx, missing, status, ids))
	}
	for _, c := range cands {
		owes, listed := status[ids[c.row.key]]
		switch {
		case listed && owes:
			if c.row.seedDone.Valid {
				d.owing = append(d.owing, c.row)
			}
			continue
		case listed && !c.row.seedDone.Valid:
			d.done = append(d.done, c.row)
		case !listed && !c.row.seedDone.Valid:
			continue
		}
		if c.step != nil {
			d.steps = append(d.steps, *c.step)
		}
	}
	return nil
}

// resolveNcoreIDs finds the nCore id of rows that have none by the info hashes
// of the hit'n'run rows. It fetches the ids one after the other, the newest
// first, and stops when every row has its id or after maxLookups. An id is
// fetched once per process, or once per run while that fails; ids that failed
// before come last, so that they cannot use up every run. taken are the ids
// other rows have. It returns the ids found, by row key, and stores them.
func (s *Store) resolveNcoreIDs(ctx context.Context, rows []cleanupRow, status map[string]bool, taken map[string]string) map[string]string {
	if s.idHash == nil {
		s.idHash, s.idFailed = map[string]string{}, map[string]int{}
	}
	found := map[string]string{}
	match := func(id, hash string) {
		i := slices.IndexFunc(rows, func(r cleanupRow) bool { return r.key == hash })
		if i < 0 || found[hash] != "" {
			return
		}
		found[hash] = id
		if _, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET ncore_id = ? WHERE info_hash = ? AND ncore_id IS NULL`, id, rows[i].hash); err != nil {
			slog.WarnContext(ctx, "Could not store the nCore id of a TorBox torrent", "error", err)
		}
	}
	// What earlier runs learned costs nothing.
	ids := slices.Collect(maps.Keys(status))
	slices.SortFunc(ids, func(a, b string) int { // as numbers, descending
		return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(b, a))
	})
	skip := map[string]bool{}
	for _, id := range taken {
		skip[id] = true
	}
	for _, id := range ids {
		if h := s.idHash[id]; h != "" {
			match(id, h)
		}
	}
	slices.SortStableFunc(ids, func(a, b string) int { return cmp.Compare(s.idFailed[a], s.idFailed[b]) })
	lookups := 0
	for _, id := range ids {
		if len(found) == len(rows) || lookups == maxLookups || ctx.Err() != nil {
			break
		}
		if _, known := s.idHash[id]; known || skip[id] {
			continue
		}
		lookups++
		h, err := s.Hitnrun.InfoHashByID(ctx, id)
		if err != nil {
			slog.WarnContext(ctx, "Could not get the info hash of an nCore torrent on the hit'n'run page", "ncore_id", id, "error", err)
			var gone *ncore.TorrentNotFoundError
			if errors.As(err, &gone) {
				s.idHash[id] = ""
			} else {
				s.idFailed[id]++
			}
			continue
		}
		h = strings.ToLower(h)
		s.idHash[id] = h
		match(id, h)
	}
	return found
}

// outcome of carrying out a plan.
type outcome struct {
	deleted []torrentstore.Unnecessary
	failed  []torrentstore.DeleteFailure
	stopped int
	// freed counts the slots the run gave back: removed or stopped torrents
	// that were active.
	freed int
}

// store writes what a run learned to the rows, before any step. A row that
// changed since it was read is left alone: the torrent was uploaded again. A
// failed write only makes the cleanup keep more, because the steps check the
// row once more.
func (s *Store) store(ctx context.Context, d decision) {
	for _, l := range d.relinks {
		if err := s.relink(ctx, l.row.hash, l.row.torboxID, l.row.created, l.id); err != nil {
			slog.WarnContext(ctx, "Could not store the TorBox id of a torrent", "error", err)
		}
	}
	mark := func(r cleanupRow, at any) {
		if _, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET seed_done_at = ? WHERE info_hash = ? AND CAST(created_at AS INTEGER) = ?`, at, r.hash, r.created); err != nil {
			slog.WarnContext(ctx, "Could not store whether a TorBox torrent is done seeding", "error", err)
		}
	}
	for _, r := range d.done {
		mark(r, s.nowMs())
	}
	for _, r := range d.owing {
		mark(r, nil)
	}
	for _, r := range d.lost {
		s.forgetLost(ctx, r)
	}
}

// guard re-reads what the decision rested on, right before the step. It
// reports why the step must not happen, or "".
func (s *Store) guard(ctx context.Context, st step, cfg config.TorboxCleanup) (string, error) {
	rows, err := s.loadRows(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(rows, func(r cleanupRow) bool { return r.hash == st.row.hash && r.owner == ours })
	if i < 0 {
		return "no longer a torrent the addon added", nil
	}
	r := rows[i]
	if r.created != st.row.created {
		return "it was added again in the meantime", nil
	}
	if st.kind != deleteQueued && !r.seedDone.Valid {
		return "it is not known to be done seeding", nil
	}
	if st.kind == stopSeeding {
		return "", nil
	}
	view, err := s.lastView(ctx, r.key)
	if err != nil {
		return "", err
	}
	var keep time.Duration
	switch {
	case st.kind == deleteQueued:
		keep = hours(cfg.QueueKeepHours)
	case isFilm(r.lastVideo):
		keep = hours(cfg.FilmKeepHours)
	default:
		keep = days(cfg.SeriesKeepDays)
	}
	if s.since(r.idleSince(st.added, view)) < keep {
		return "it was requested in the meantime", nil
	}
	return "", nil
}

// execute stores what the plan learned and carries out its steps. stopAllowed
// false skips stop_seeding. A step that fails or is no longer justified is kept
// and logged.
func (s *Store) execute(ctx context.Context, key string, cfg config.TorboxCleanup, d decision, stopAllowed bool) outcome {
	var out outcome
	if ctx.Err() != nil {
		return out
	}
	s.store(ctx, d)
	for _, st := range d.steps {
		if ctx.Err() != nil {
			break
		}
		if st.kind == stopSeeding && !stopAllowed {
			continue
		}
		if s.beforeStep != nil {
			s.beforeStep(st.row.key)
		}
		if why, err := s.guard(ctx, st, cfg); err != nil || why != "" {
			if err != nil {
				why = err.Error()
			}
			slog.InfoContext(ctx, "Keeping TorBox torrent", "name", st.name, "reason", why)
			continue
		}
		label := torrentstore.Unnecessary{InfoHash: st.row.key, Name: st.name}
		fail := func(err error) {
			slog.ErrorContext(ctx, "Failed to clean up a TorBox torrent", "name", st.name, "rule", st.rule, "error", err)
			f := torrentstore.DeleteFailure{Torrent: label}
			f.Error.Message = err.Error()
			out.failed = append(out.failed, f)
		}
		switch st.kind {
		case stopSeeding:
			if err := s.Torbox.StopSeeding(ctx, key, st.torrentID); err != nil {
				// Never a reason to delete instead.
				slog.WarnContext(ctx, "Keeping TorBox torrent: stopping its seeding failed", "name", st.name, "error", err)
				continue
			}
			slog.InfoContext(ctx, "Stopped seeding TorBox torrent", "name", st.name, "rule", st.rule)
			out.stopped++
			if st.active {
				out.freed++
			}
		case deleteTorrent:
			if err := s.Torbox.DeleteTorrent(ctx, key, st.torrentID); err != nil {
				fail(err)
				continue
			}
			slog.InfoContext(ctx, "Deleted TorBox torrent", "name", st.name, "rule", st.rule)
			s.forget(ctx, st.row)
			out.deleted = append(out.deleted, label)
			if st.active {
				out.freed++
			}
		case deleteQueued:
			if err := s.Torbox.ControlQueued(ctx, key, st.torrentID, torbox.QueueDelete); err != nil {
				fail(err)
				continue
			}
			slog.InfoContext(ctx, "Removed TorBox queue entry", "name", st.name, "rule", st.rule)
			s.forget(ctx, st.row)
			out.deleted = append(out.deleted, label)
		}
	}
	return out
}

// forget drops the row of a torrent that is gone from TorBox, so that a new
// upload starts afresh. A row that changed since it was read stays: a play
// uploaded the torrent again while TorBox was removing the old one.
func (s *Store) forget(ctx context.Context, r cleanupRow) {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM torbox_torrents WHERE info_hash = ? AND torbox_id = ? AND CAST(created_at AS INTEGER) = ?`,
		r.hash, r.torboxID, r.created); err != nil {
		slog.WarnContext(ctx, "Could not drop the mapping of a removed TorBox torrent", "error", err)
	}
}

// cleanupSettings are what a cleanup needs from the stored configuration.
type cleanupSettings struct {
	key     string
	cfg     config.TorboxCleanup
	torbox  bool // the target is TorBox
	enabled bool // delete after hit'n'run is on
}

func (s *Store) settings(ctx context.Context) (cleanupSettings, error) {
	set, err := s.swapSettings(ctx)
	if err != nil || !set.torbox {
		return set, err
	}
	// A value out of range would make everything look old.
	if err := set.cfg.Validate(); err != nil {
		return cleanupSettings{}, fmt.Errorf("the stored TorBox cleanup settings are invalid, so nothing is cleaned up: %w", err)
	}
	return set, nil
}

// runState tells what an automatic run did.
type runState int

const (
	// notTorbox: the target is not TorBox. Nothing was asked of anybody.
	notTorbox runState = iota
	// off: delete after hit'n'run is off.
	off
	ran
)

// runCleanup is one automatic run, with the settings stored now. It does
// nothing, and calls neither TorBox nor nCore, unless the target is TorBox and
// delete after hit'n'run is on. When only nCore's page cannot be read, the
// outcome has the queue entries it removed and the error says why there is
// nothing else.
func (s *Store) runCleanup(ctx context.Context) (runState, outcome, error) {
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	set, err := s.settings(ctx)
	if err != nil {
		return notTorbox, outcome{}, err
	}
	if !set.torbox {
		return notTorbox, outcome{}, nil
	}
	if !set.enabled {
		return off, outcome{}, nil
	}
	d, err := s.plan(ctx, set.key, set.cfg)
	if err != nil {
		return ran, outcome{}, err
	}
	return ran, s.execute(ctx, set.key, set.cfg, d, true), d.pageErr
}

// Unnecessary lists what the cleanup would delete now: torrents and queue
// entries, like DeleteUnnecessary would. It changes nothing on TorBox. It
// works whatever the delete-after-hit'n'run switch says.
func (s *Store) Unnecessary(ctx context.Context) ([]torrentstore.Unnecessary, error) {
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	out := []torrentstore.Unnecessary{}
	if !set.torbox {
		return out, nil
	}
	d, err := s.plan(ctx, set.key, set.cfg)
	if err := cmp.Or(err, d.pageErr); err != nil {
		return nil, err
	}
	for _, st := range d.steps {
		if st.kind != stopSeeding {
			out = append(out, torrentstore.Unnecessary{InfoHash: st.row.key, Name: st.name})
		}
	}
	return out, nil
}

// DeleteUnnecessary deletes what Unnecessary lists, by the same rules and
// checks as the automatic cleanup, but stops no seeding.
func (s *Store) DeleteUnnecessary(ctx context.Context) (torrentstore.DeleteResult, error) {
	res := torrentstore.DeleteResult{Deleted: []torrentstore.Unnecessary{}, Failed: []torrentstore.DeleteFailure{}}
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	set, err := s.settings(ctx)
	if err != nil || !set.torbox {
		return res, err
	}
	d, err := s.plan(ctx, set.key, set.cfg)
	if err := cmp.Or(err, d.pageErr); err != nil {
		return res, err
	}
	out := s.execute(ctx, set.key, set.cfg, d, false)
	res.Deleted = append(res.Deleted, out.deleted...)
	res.Failed = append(res.Failed, out.failed...)
	return res, nil
}

// Delete removes one torrent, or queue entry, the addon added, at once and
// whatever the seeding rules say, so it can cause a hit and run. Anything else
// is a 404, also another copy of a torrent whose own copy is gone: the addon
// never touches torrents it did not add.
func (s *Store) Delete(ctx context.Context, infoHash string) error {
	infoHash = strings.ToLower(infoHash)
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	rows, err := s.loadRows(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(r cleanupRow) bool { return r.key == infoHash })
	if i < 0 {
		return httpx.Errorf(http.StatusNotFound, "The addon did not add this torrent to TorBox.")
	}
	row := rows[i]
	key, err := s.APIKey(ctx)
	if err != nil {
		return err
	}
	torrents, err := s.Torbox.ListAll(ctx, key)
	if err != nil {
		return err
	}
	queued, err := s.Torbox.ListQueued(ctx, key)
	if err != nil {
		return err
	}
	if len(s.settleOwners(ctx, []cleanupRow{row}, torrents, queued)) == 0 {
		return httpx.Errorf(http.StatusNotFound, "The addon did not add this torrent to TorBox, or it is no longer there.")
	}
	if t, ok := row.active(torrents); ok {
		if err := s.Torbox.DeleteTorrent(ctx, key, t.ID); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Deleted TorBox torrent", "name", t.Name, "rule", "deleted by the admin")
		s.forget(ctx, row)
		return nil
	}
	if q, ok := row.queued(queued); ok {
		if err := s.Torbox.ControlQueued(ctx, key, q.ID, torbox.QueueDelete); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Removed TorBox queue entry", "name", q.Name, "rule", "deleted by the admin")
		s.forget(ctx, row)
		return nil
	}
	return httpx.Errorf(http.StatusNotFound, "The torrent the addon added is not on TorBox.")
}
