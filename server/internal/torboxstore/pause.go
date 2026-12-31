package torboxstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
)

// When every slot is taken, the addon stops the seeding of one of its own
// torrents to make room for a clicked one, and resumes it later. A torrent that
// is stopped and forgotten is a hit and run, so the pause is stored before the
// stop is sent, and it is over only once TorBox has clearly listed the torrent
// as active again. Every doubtful case keeps it stored.
const (
	// slotGrace is how long a stop may take to show at TorBox. Until then the
	// torrent may still be listed as active, and a refused start says nothing
	// about the number of slots.
	slotGrace = time.Hour
	// resumeRetry is the least time between two tries to resume a torrent, unless
	// a slot came free after a refusal for want of one.
	resumeRetry = time.Hour
	// maxPause is how long a pause waits for the click or the download it was
	// made for. Both can be stuck for good; after this the torrent is resumed as
	// soon as there is a slot.
	maxPause = 24 * time.Hour
	// goneAfter is how long a paused torrent must be missing from TorBox before
	// the addon believes that it is gone. The API key may be another account's
	// for a while.
	goneAfter = 7 * 24 * time.Hour
)

// pause is why and since when the seeding of a torrent is stopped.
type pause struct {
	at      sql.NullInt64  // ms; not valid: the torrent is not paused
	madeFor sql.NullString // the info hash of the download that it made room for
	id      sql.NullInt64  // the TorBox id of the stopped torrent
}

// of reports whether t is the torrent that was stopped, and not a later copy.
func (p pause) of(t torbox.Torrent) bool { return p.at.Valid && p.id.Int64 == t.ID }

// pausedWithin reports whether the pause is younger than d. One from the future
// (the clock was wrong) is not, or it would never end.
func (s *Store) pausedWithin(p pause, d time.Duration) bool {
	age := s.since(p.at.Int64)
	return p.at.Valid && age >= 0 && age < d
}

// madeRoomFor lists the rows of the torrents that were paused for the click on
// the torrent infoHash. A pause from before that torrent was added was for an
// earlier copy.
func madeRoomFor(rows []cleanupRow, infoHash string) []cleanupRow {
	var added int64
	if i := slices.IndexFunc(rows, func(r cleanupRow) bool { return r.key == infoHash }); i >= 0 {
		added = rows[i].created
	}
	var out []cleanupRow
	for _, r := range rows {
		if r.pause.at.Valid && r.pause.madeFor.String == infoHash && r.pause.at.Int64 >= added {
			out = append(out, r)
		}
	}
	return out
}

// storedSettings are the settings for a pause or a resume, whatever the target
// is. The key is "" when none is stored. A pause or a resume does not depend on
// the periods, so one that is out of range must not keep a torrent from being
// resumed: it only means that no cleanup runs.
func (s *Store) storedSettings(ctx context.Context) (cleanupSettings, error) {
	c, err := s.Config.Get(ctx)
	if err != nil || c == nil {
		return cleanupSettings{}, err
	}
	set := cleanupSettings{torbox: c.DownloadTarget == config.TargetTorbox, cfg: c.TorboxCleanup}
	set.enabled = set.torbox && c.DeleteAfterHitnrun && set.cfg.Validate() == nil
	set.key, err = s.Config.TorboxAPIKey(ctx)
	return set, err
}

// swapSettings are storedSettings, but empty unless the target is TorBox, and
// with an error when there is no key.
func (s *Store) swapSettings(ctx context.Context) (cleanupSettings, error) {
	set, err := s.storedSettings(ctx)
	if err != nil || !set.torbox {
		return cleanupSettings{}, err
	}
	if set.key, err = s.APIKey(ctx); err != nil {
		return cleanupSettings{}, err
	}
	return set, nil
}

// countActive counts the torrents that hold a slot.
func countActive(all []torbox.Torrent) int {
	n := 0
	for _, t := range all {
		if t.Active {
			n++
		}
	}
	return n
}

// --- pausing -----------------------------------------------------------------

// pauseResult is what pauseSeeding did.
type pauseResult int

const (
	// nothingToPause: no torrent may be stopped now, for any click.
	nothingToPause pauseResult = iota
	// notNeeded: the click is not in the queue any more, or a torrent was paused
	// for it already.
	notNeeded
	// paused: a torrent was stopped, or may have been.
	paused
)

// pauseSeeding stops the seeding of one of the addon's torrents to make room for
// the queue entry clicked: one that is past its hit'n'run if there is any, and of
// those, or else of all, the one with the most seeding time left. When TorBox refuses for a
// reason that can lie in that torrent, the next one is tried. One torrent at most
// is stopped for a click. isWanted tells the torrents that users wait for. With
// an error nothing was stopped.
func (s *Store) pauseSeeding(ctx context.Context, clicked string, isWanted func(infoHash string) bool) (pauseResult, error) {
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	set, err := s.swapSettings(ctx)
	if err != nil || !set.torbox {
		return nothingToPause, err
	}
	rows, err := s.loadRows(ctx)
	if err != nil {
		return nothingToPause, err
	}
	if len(madeRoomFor(rows, clicked)) > 0 {
		return notNeeded, nil
	}
	all, err := s.Torbox.ListAll(ctx, set.key)
	if err != nil {
		return nothingToPause, err
	}
	queued, err := s.Torbox.ListQueued(ctx, set.key)
	if err != nil {
		return nothingToPause, err
	}
	entry := slices.IndexFunc(queued, func(q torbox.Queued) bool { return q.Hash == clicked })
	if entry < 0 {
		return notNeeded, nil
	}
	rows = s.settleOwners(ctx, rows, all, queued)
	cands := pauseCandidates(rows, all, func(h string) bool { return h == clicked || isWanted(h) })
	s.refreshDone(ctx, cands)
	sortCandidates(cands)
	for _, c := range cands {
		stopped, err := s.pauseOne(ctx, set.key, c, clicked)
		if stopped {
			slog.InfoContext(ctx, "Paused seeding to make room", "name", c.t.Name, "for", queued[entry].Name)
			return paused, nil
		}
		if !torbox.RefusedItem(err) {
			return nothingToPause, err
		}
		slog.WarnContext(ctx, "TorBox refused to stop a torrent; trying the next one", "name", c.t.Name, "error", err)
	}
	return nothingToPause, nil
}

// candidate is a torrent that may be paused.
type candidate struct {
	r cleanupRow
	t torbox.Torrent
}

// pauseCandidates lists the torrents that may be stopped among the addon's own
// rows: finished and active, not wanted by anybody.
func pauseCandidates(rows []cleanupRow, all []torbox.Torrent, isWanted func(string) bool) []candidate {
	var out []candidate
	for _, r := range rows {
		t, ok := r.active(all)
		if !ok || !t.DownloadFinished || !t.Active || isWanted(r.key) {
			continue
		}
		// Not one that is stored as paused: it is stopped, and the list lags, or it
		// was just resumed. Not one without an id either: it is about to get one.
		if r.pause.at.Valid || r.torboxID == 0 {
			continue
		}
		out = append(out, candidate{r, t})
	}
	return out
}

// sortCandidates puts the best torrent to stop first. One that nCore needs no
// more seeding of goes before all that owe it, or may. Then the most seeding time
// left goes first. TorBox may not tell the time (0), which counts as the least;
// of equals the newest goes.
func sortCandidates(cands []candidate) {
	owes := func(c candidate) int {
		if c.r.seedDone.Valid {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(cands, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(owes(a), owes(b)), cmp.Compare(b.t.SeedLeft, a.t.SeedLeft), cmp.Compare(b.r.created, a.r.created))
	})
}

// refreshDone reads from nCore's hit'n'run page which of the candidates are done
// seeding, and stores it: without the cleanup nobody else does. It asks only when
// there is a choice, and only for torrents that may count as done and whose nCore
// id is known. For the others, and when the page cannot be read, the stored
// answer counts.
func (s *Store) refreshDone(ctx context.Context, cands []candidate) {
	if len(cands) < 2 {
		return
	}
	var ask []checked
	for _, c := range cands {
		if at, ok := addedAt(c.r, c.t); ok && s.since(at) >= minAge && c.r.ncoreID.String != "" {
			ask = append(ask, checked{row: c.r})
		}
	}
	if len(ask) == 0 {
		return
	}
	var d decision
	if err := s.askNcore(ctx, ask, &d); err != nil {
		slog.WarnContext(ctx, "Choosing the TorBox torrent to pause by what is stored: nCore's hit'n'run page could not be read", "error", err)
		return
	}
	s.store(ctx, d)
	set := func(rows []cleanupRow, done sql.NullInt64) {
		for _, r := range rows {
			i := slices.IndexFunc(cands, func(c candidate) bool { return c.r.key == r.key })
			cands[i].r.seedDone = done
		}
	}
	set(d.done, sql.NullInt64{Int64: s.nowMs(), Valid: true})
	set(d.owing, sql.NullInt64{})
}

// pauseOne stops one torrent to make room for clicked. It reports true also when
// TorBox gave no clear answer. With an error the torrent was not stopped, and it
// counts as such.
func (s *Store) pauseOne(ctx context.Context, key string, c candidate, clicked string) (bool, error) {
	// Before the stop: whatever happens to the answer, the pause is known.
	p := pause{
		at:      sql.NullInt64{Int64: s.nowMs(), Valid: true},
		madeFor: sql.NullString{String: clicked, Valid: true},
		id:      sql.NullInt64{Int64: c.t.ID, Valid: true},
	}
	if err := s.setPause(ctx, c.r, p); err != nil {
		return false, err
	}
	err := s.Torbox.StopSeeding(ctx, key, c.t.ID)
	if err == nil {
		return true, nil
	}
	if !torbox.Refused(err) {
		slog.WarnContext(ctx, "TorBox gave no clear answer to a stop; the torrent counts as paused", "name", c.t.Name, "error", err)
		return true, nil
	}
	c.r.pause = p
	if undoErr := s.setPause(ctx, c.r, pause{}); undoErr != nil {
		// Harmless: the pause ends when the torrent is seen active. But it counts
		// for the click, so no other torrent may be stopped.
		return false, fmt.Errorf("undoing a pause that TorBox refused: %w", undoErr)
	}
	return false, err
}

// setPause changes the stored pause of r. It fails when the row is no longer the
// one that was read: the torrent was uploaded again, or given up.
func (s *Store) setPause(ctx context.Context, r cleanupRow, p pause) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE torbox_torrents SET seed_paused_at = ?, seed_paused_for = ?, seed_paused_id = ?
		WHERE info_hash = ? AND torbox_id = ? AND CAST(created_at AS INTEGER) = ? AND added_by_addon = ?
			AND seed_paused_at IS ? AND seed_paused_for IS ?`,
		p.at, p.madeFor, p.id, r.hash, r.torboxID, r.created, ours, r.pause.at, r.pause.madeFor)
	if err != nil {
		return fmt.Errorf("storing the pause of %s: %w", r.key, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("storing the pause of %s: %w", r.key, err)
	}
	if n != 1 {
		return errors.New("the TorBox torrent " + r.key + " changed in the meantime")
	}
	return nil
}

// handOver settles who got the slot of a paused torrent. A click can be started
// in the slot that was made for another one, which still waits in the queue. The
// pause then belongs to the started one: the old torrent waits for that download,
// and another torrent may be paused for the click that waits. started are the
// torrents that TorBox started just now, gone the clicked ones that left the
// queue some other way: those count only when they are active. queued is the
// queue from before. A failure leaves the pauses as they are.
func (s *Store) handOver(ctx context.Context, key string, started, gone []string, queued []torbox.Queued) {
	if len(started)+len(gone) == 0 {
		return
	}
	giveUp := func(err error) {
		slog.WarnContext(ctx, "Could not note which download got the slot of a paused TorBox torrent", "error", err)
	}
	// Also when the run is cut short: the downloads have started.
	stored := context.WithoutCancel(ctx)
	rows, err := s.loadRows(stored)
	if err != nil {
		giveUp(err)
		return
	}
	var spare []cleanupRow // paused for a click that still waits
	for _, q := range queued {
		if !slices.Contains(started, q.Hash) {
			spare = append(spare, madeRoomFor(rows, q.Hash)...)
		}
	}
	if len(spare) == 0 {
		return
	}
	slices.SortStableFunc(spare, func(a, b cleanupRow) int { return cmp.Compare(a.pause.at.Int64, b.pause.at.Int64) })
	if len(gone) > 0 {
		all, err := s.Torbox.ListAll(ctx, key)
		if err != nil {
			giveUp(err)
		}
		gone = slices.DeleteFunc(gone, func(h string) bool {
			return !slices.ContainsFunc(all, func(t torbox.Torrent) bool { return t.Hash == h && t.Active })
		})
	}
	for _, h := range slices.Concat(started, gone) {
		if len(spare) == 0 {
			return
		}
		// Whatever its age: the row of a started torrent gets a new time, and it must
		// not take one pause after the other.
		if slices.ContainsFunc(rows, func(r cleanupRow) bool { return r.pause.at.Valid && r.pause.madeFor.String == h }) {
			continue
		}
		r, p := spare[0], spare[0].pause
		spare = spare[1:]
		p.madeFor.String = h
		if err := s.setPause(stored, r, p); err != nil {
			giveUp(err)
			continue
		}
		slog.InfoContext(ctx, "Another download got the slot of a paused TorBox torrent", "info_hash", r.key, "for", h)
	}
}

// --- resuming ----------------------------------------------------------------

// pauseKey is one pause of one torrent.
type pauseKey struct {
	infoHash string
	at       int64
}

func (r cleanupRow) pauseKey() pauseKey { return pauseKey{r.key, r.pause.at.Int64} }

// resumeState is what resumeSeeding remembers between its runs. It is in memory
// only: after a restart pauses are kept longer, and one try too many is harmless.
type resumeState struct {
	// tried is when TorBox last accepted the resume, or refused it for another
	// reason than full slots.
	tried map[pauseKey]time.Time
	// asked are the pauses for which TorBox got a resume that it did not refuse:
	// it accepted it, or its answer was lost.
	asked map[pauseKey]bool
	// active is since when every look found the torrent active.
	active map[pauseKey]time.Time
	// missing is since when every look found the torrent to be gone.
	missing map[pauseKey]time.Time
	// fullAt is when TorBox last refused a resume because every slot is taken,
	// zero for never, and fullActive how many torrents were active then.
	fullAt     time.Time
	fullActive int
}

func newResumeState() *resumeState {
	return &resumeState{tried: map[pauseKey]time.Time{}, asked: map[pauseKey]bool{},
		active: map[pauseKey]time.Time{}, missing: map[pauseKey]time.Time{}}
}

// mayTry reports whether a resume is worth asking for now.
func (st *resumeState) mayTry(k pauseKey, active int, now time.Time) bool {
	if at, ok := st.tried[k]; ok && now.Sub(at) < resumeRetry {
		return false
	}
	return st.fullAt.IsZero() || active < st.fullActive || now.Sub(st.fullAt) >= resumeRetry
}

// keep forgets everything about pauses that are over.
func (st *resumeState) keep(rows []cleanupRow) {
	over := func(k pauseKey) bool {
		return !slices.ContainsFunc(rows, func(r cleanupRow) bool { return r.pauseKey() == k })
	}
	for _, m := range []map[pauseKey]time.Time{st.tried, st.active, st.missing} {
		maps.DeleteFunc(m, func(k pauseKey, _ time.Time) bool { return over(k) })
	}
	maps.DeleteFunc(st.asked, func(k pauseKey, _ bool) bool { return over(k) })
}

// since is when an unbroken row of looks with the same result began: it notes
// now when this is the first.
func since(m map[pauseKey]time.Time, k pauseKey, now time.Time) time.Time {
	if _, ok := m[k]; !ok {
		m[k] = now
	}
	return m[k]
}

// pausedRows reads the rows whose seeding is paused, in the order to resume
// them: first those that may still owe seeding, then the longest paused.
func (s *Store) pausedRows(ctx context.Context) ([]cleanupRow, error) {
	rows, err := s.loadRows(ctx)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(r cleanupRow) bool { return !r.pause.at.Valid || r.owner != ours })
	slices.SortStableFunc(rows, func(a, b cleanupRow) int {
		if a.seedDone.Valid != b.seedDone.Valid {
			if b.seedDone.Valid {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.pause.at.Int64, b.pause.at.Int64)
	})
	return rows, nil
}

// staysStopped reports that the cleanup would stop the torrent again on its next
// run: a series past its hit'n'run. It keeps its pause, because nCore may list it
// as owing after all, and its row goes when the cleanup deletes the torrent.
func (set cleanupSettings) staysStopped(r cleanupRow) bool {
	return set.enabled && set.cfg.StopSeedingSeries && !isFilm(r.lastVideo) && r.seedDone.Valid
}

// resumeSeeding resumes the paused torrents whose download has finished, failed
// or is gone, and ends the pauses that are over. Nothing is stopped to make room
// for a resume, and queue entries that users wait for (isWanted) go first. It
// works with any download target: the addon stopped the torrents, so it must
// start them again. Without a torrent to resume, or a key, it asks TorBox
// nothing.
func (s *Store) resumeSeeding(ctx context.Context, isWanted func(infoHash string) bool, st *resumeState) {
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	giveUp := func(err error) {
		slog.WarnContext(ctx, "Not resuming paused TorBox torrents now", "error", err)
	}
	rows, err := s.pausedRows(ctx)
	if err != nil {
		giveUp(err)
		return
	}
	st.keep(rows)
	set, err := s.storedSettings(ctx)
	if err != nil {
		giveUp(err)
		return
	}
	rows = slices.DeleteFunc(rows, set.staysStopped)
	if len(rows) == 0 || set.key == "" {
		return
	}
	all, err := s.Torbox.ListAll(ctx, set.key)
	if err != nil {
		giveUp(err)
		return
	}
	queued, err := s.Torbox.ListQueued(ctx, set.key)
	if err != nil {
		giveUp(err)
		return
	}
	// With another target nothing starts the queue entries.
	clickWaits := set.torbox && slices.ContainsFunc(queued, func(q torbox.Queued) bool { return isWanted(q.Hash) })
	active := countActive(all)
	for _, r := range rows {
		if ctx.Err() != nil {
			return
		}
		k, now := r.pauseKey(), s.nowFn()
		i := slices.IndexFunc(all, func(t torbox.Torrent) bool { return t.Hash == r.key && r.pause.of(t) })
		if i < 0 {
			delete(st.active, k)
			s.noteGone(ctx, r, all, queued, st)
			continue
		}
		t := all[i]
		delete(st.missing, k)
		if t.Active {
			// One list can be stale, and all of them while the stop does not show.
			lags := !st.asked[k] && s.pausedWithin(r.pause, slotGrace)
			if now.Sub(since(st.active, k, now)) >= resumeInterval && !lags {
				s.endPause(ctx, r, t.Name, "Seeding again")
			}
			continue
		}
		delete(st.active, k)
		if s.pausedWithin(r.pause, clickGrace) {
			continue // the download may not be listed yet
		}
		waits := clickWaits || downloading(all, r.pause.madeFor.String)
		if waits && s.since(r.pause.at.Int64) < maxPause {
			continue
		}
		if !st.mayTry(k, active, now) {
			continue
		}
		err := s.Torbox.ResumeTorrent(ctx, set.key, t.ID)
		if !torbox.Refused(err) {
			st.asked[k] = true
		}
		switch {
		case err == nil:
			// It stays paused until TorBox lists it as active.
			slog.InfoContext(ctx, "Asked TorBox to seed a paused torrent again", "name", t.Name)
			st.tried[k], st.fullAt = now, time.Time{}
			active++
		case torbox.IsActiveLimit(err):
			slog.InfoContext(ctx, "No free slot to seed a paused TorBox torrent again; it stays paused", "name", t.Name)
			st.fullAt, st.fullActive = now, active // so the others are not tried
		default:
			slog.WarnContext(ctx, "Could not resume a paused TorBox torrent", "name", t.Name, "error", err)
			if torbox.Refused(err) {
				st.tried[k] = now
			}
		}
	}
}

// downloading reports whether the torrent infoHash holds a slot to download.
func downloading(all []torbox.Torrent, infoHash string) bool {
	return slices.ContainsFunc(all, func(t torbox.Torrent) bool {
		return t.Hash == infoHash && t.Active && !t.DownloadFinished && !failedState.MatchString(t.DownloadState)
	})
}

// noteGone ends the pause of a torrent that every look for goneAfter found
// missing from TorBox. While its info hash waits in the queue it is not gone. An
// empty list is no proof of anything, so the time starts again.
func (s *Store) noteGone(ctx context.Context, r cleanupRow, all []torbox.Torrent, queued []torbox.Queued, st *resumeState) {
	k, now := r.pauseKey(), s.nowFn()
	if len(all) == 0 || slices.ContainsFunc(queued, func(q torbox.Queued) bool { return q.Hash == r.key }) {
		delete(st.missing, k)
		return
	}
	if now.Sub(since(st.missing, k, now)) >= goneAfter {
		s.endPause(ctx, r, r.key, "A paused TorBox torrent is gone")
	}
}

// endPause drops the stored pause and logs why.
func (s *Store) endPause(ctx context.Context, r cleanupRow, name, why string) {
	if err := s.setPause(ctx, r, pause{}); err != nil {
		slog.WarnContext(ctx, "Could not end the pause of a TorBox torrent", "name", name, "error", err)
		return
	}
	slog.InfoContext(ctx, why, "name", name)
}
