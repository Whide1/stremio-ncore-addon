package torboxstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
)

// --- fakes -------------------------------------------------------------------

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeHitnrun is nCore's hit'n'run page and the torrents behind its ids.
type fakeHitnrun struct {
	mu        sync.Mutex
	status    map[string]bool   // nCore id -> still owes seeding
	statusErr error             // the page is not the hit'n'run page
	hashes    map[string]string // nCore id -> info hash
	hashErr   map[string]error
	statusN   int
	hashCalls []string
	// afterStatus runs once the page was read, before its answer is used.
	afterStatus func()
}

func (f *fakeHitnrun) SeedStatus(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	f.statusN++
	out, err, after := maps.Clone(f.status), f.statusErr, f.afterStatus
	f.mu.Unlock()
	if after != nil {
		after()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (f *fakeHitnrun) InfoHashByID(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	f.hashCalls = append(f.hashCalls, id)
	err, hash := f.hashErr[id], f.hashes[id]
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return hash, nil
}

func (f *fakeHitnrun) calls() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statusN, slices.Clone(f.hashCalls)
}

// cenv is an env for the cleanup: a fixed clock, a fake nCore hit'n'run page,
// and the cleanup switched on.
type cenv struct {
	env
	hn  *fakeHitnrun
	clk *clock
}

var epoch = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func newCleanupEnv(t *testing.T) cenv {
	t.Helper()
	e := newEnv(t)
	c := cenv{env: e, hn: &fakeHitnrun{status: map[string]bool{}, hashes: map[string]string{}, hashErr: map[string]error{}}, clk: &clock{t: epoch}}
	e.store.Now = c.clk.Now
	e.store.Hitnrun = c.hn
	if _, err := e.db.Exec(`UPDATE configuration SET delete_after_hitnrun = 1`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.tb.mu.Lock()
		defer e.tb.mu.Unlock()
		if len(e.tb.badBody) > 0 {
			t.Errorf("TorBox control bodies without exactly an id and an operation: %q", e.tb.badBody)
		}
	})
	return c
}

func hashN(n int) string  { return fmt.Sprintf("%040x", n) }
func ncoreN(n int) string { return strconv.Itoa(1000 + n) }

// tor describes a torrent of the addon on TorBox and in the database. The
// zero value is an old, finished, active film with a known nCore id.
type tor struct {
	n        int
	added    time.Duration // how long ago the addon added it; default 48 h
	video    string        // last_video_id; default "tt1" (a film); "-" for NULL
	noNcore  bool
	seedDone time.Duration // > 0: seed_done_at that long ago
	foreign  bool          // not added by the addon
	oldRow   bool          // from before the migration: nobody knows yet who added it
	viewed   time.Duration // > 0: the last view was that long ago
	running  bool          // not finished
	passive  bool          // finished, but not active (stopped)
	queued   bool          // in the queue instead of active
	queuedAt string        // created_at of the queue entry
	noID     bool          // the row has no TorBox id: TorBox started a queued torrent
	// createdAt and cachedAt are TorBox's own times of the torrent.
	createdAt, cachedAt any
	eta                 any // TorBox's eta in seconds
}

func (c cenv) add(t *testing.T, s tor) {
	t.Helper()
	if s.added == 0 {
		s.added = 48 * time.Hour
	}
	hash, name := hashN(s.n), fmt.Sprintf("Torrent.%d", s.n)
	id := int64(100 + s.n)
	var video, ncoreID, seedDone any
	switch s.video {
	case "":
		video = "tt1"
	case "-":
	default:
		video = s.video
	}
	if !s.noNcore {
		ncoreID = ncoreN(s.n)
	}
	if s.seedDone > 0 {
		seedDone = c.clk.Now().Add(-s.seedDone).UnixMilli()
	}
	added := 1
	if s.foreign {
		added = 0
	}
	if s.oldRow {
		added = 2
	}
	rowID := id
	if s.queued || s.noID {
		rowID = 0
	}
	if _, err := c.db.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, created_at, ncore_id, last_video_id, seed_done_at, added_by_addon)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, hash, rowID, c.clk.Now().Add(-s.added).UnixMilli(), ncoreID, video, seedDone, added); err != nil {
		t.Fatal(err)
	}
	if s.queued {
		c.tb.set(func(f *fakeTorbox) {
			f.queue = append(f.queue, apiQueued{ID: 900 + int64(s.n), Hash: strings.ToUpper(hash), Name: name, CreatedAt: s.queuedAt})
		})
	} else {
		c.tb.put(apiTorrent{ID: id, Hash: strings.ToUpper(hash), Name: name, DownloadFinished: !s.running, Active: !s.passive,
			Progress: 1, DownloadState: "uploading", CreatedAt: s.createdAt, CachedAt: s.cachedAt, Eta: s.eta})
	}
	if s.viewed > 0 {
		c.view(t, s.n, s.viewed)
	}
}

func (c cenv) view(t *testing.T, n int, ago time.Duration) {
	t.Helper()
	var uid int64
	if err := c.db.QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	at := c.clk.Now().Add(-ago).UnixMilli()
	if _, err := c.db.Exec(`INSERT INTO users_torrents (user_id, torrent_info_hash, created_at, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, torrent_info_hash) DO UPDATE SET updated_at = excluded.updated_at`, uid, hashN(n), at, at); err != nil {
		t.Fatal(err)
	}
}

// done marks the nCore torrent n as listed with "-".
func (c cenv) done(n int) { c.hn.mu.Lock(); c.hn.status[ncoreN(n)] = false; c.hn.mu.Unlock() }
func (c cenv) owes(n int) { c.hn.mu.Lock(); c.hn.status[ncoreN(n)] = true; c.hn.mu.Unlock() }

func (c cenv) run(t *testing.T) (runState, outcome, error) {
	t.Helper()
	return c.store.runCleanup(context.Background())
}

func (c cenv) mustRun(t *testing.T) outcome {
	t.Helper()
	state, out, err := c.run(t)
	if err != nil || state != ran {
		t.Fatalf("run = %v, %v", state, err)
	}
	return out
}

func (c cenv) expectControls(t *testing.T, want ...string) {
	t.Helper()
	got := c.tb.controlsDone()
	if !slices.Equal(got, want) {
		t.Fatalf("TorBox was asked %q, want %q", got, want)
	}
}

func (c cenv) mustExec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := c.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (c cenv) rowExists(t *testing.T, n int) bool { return c.row(t, hashN(n)).found }

func delCtl(n int) string  { return fmt.Sprintf("delete:%d", 100+n) }
func stopCtl(n int) string { return fmt.Sprintf("stop_seeding:%d", 100+n) }

// --- the safety conditions ---------------------------------------------------

func TestOwesSeedingIsKept(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1})
	c.owes(1)
	c.mustRun(t)
	c.expectControls(t)
	if r := c.row(t, hashN(1)); r.seedDone.Valid {
		t.Fatal("stored as done")
	}
}

func TestNotOnTheHitnrunPageIsKept(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1})
	c.done(2) // another torrent is listed, not this one
	if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("the admin list has %v, %v", list, err)
	}
	c.mustRun(t)
	c.expectControls(t)
}

// Without the page, no torrent is stopped or deleted, also not one stored as
// done. The queue owes nothing, so it is still cleaned.
func TestPageErrorStopsAndDeletesNoTorrent(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1})
	c.add(t, tor{n: 2, seedDone: time.Hour})
	c.add(t, tor{n: 3, queued: true, added: 48 * time.Hour})
	c.add(t, tor{n: 4, video: "tt2:1:1", seedDone: time.Hour}) // would be stopped
	c.done(1)
	c.hn.statusErr = errors.New("the response is not nCore's hit'n'run page")
	if _, _, err := c.run(t); err == nil {
		t.Fatal("want an error")
	}
	c.expectControls(t, "queue-delete:903")
	for _, n := range []int{1, 2, 4} {
		if r := c.row(t, hashN(n)); !r.found || r.seedDone.Valid != (n != 1) {
			t.Errorf("row %d = %+v", n, r)
		}
	}
	// The admin gets the error instead of half a list.
	if list, err := c.store.Unnecessary(context.Background()); err == nil {
		t.Errorf("list = %v, want an error", list)
	}
	if res, err := c.store.DeleteUnnecessary(context.Background()); err == nil {
		t.Errorf("result = %+v, want an error", res)
	}
	c.expectControls(t, "queue-delete:903")
}

func TestUnder24HoursIsKept(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, added: 23*time.Hour + 59*time.Minute})
	c.done(1)
	c.mustRun(t)
	c.expectControls(t)
	if n, _ := c.hn.calls(); n != 0 {
		t.Fatal("nCore was asked about a torrent that is too young")
	}
	// Even when the film rule alone would delete it.
	c.add(t, tor{n: 2, added: 24 * time.Hour})
	c.done(2)
	c.mustRun(t)
	c.expectControls(t, delCtl(2))
}

func TestNotFinishedIsKept(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, running: true})
	c.done(1)
	c.mustRun(t)
	c.expectControls(t)
	if n, _ := c.hn.calls(); n != 0 {
		t.Fatal("nCore was asked about an unfinished torrent")
	}
}

func TestFilmKeptAt11HoursDeletedAt13(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 11 * time.Hour})
	c.add(t, tor{n: 2, viewed: 13 * time.Hour})
	c.done(1)
	c.done(2)
	out := c.mustRun(t)
	c.expectControls(t, delCtl(2))
	if len(out.deleted) != 1 || out.deleted[0].InfoHash != hashN(2) || out.deleted[0].Name != "Torrent.2" || out.freed != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	if !c.rowExists(t, 1) || c.rowExists(t, 2) {
		t.Fatal("rows: the deleted torrent's row must go, the kept one stay")
	}
}

// A view from before the torrent was added (an earlier copy) does not count,
// and the age counts from the time added.
func TestFilmIdleCountsFromTheTimeAdded(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, added: 30 * time.Hour, viewed: 40 * time.Hour})
	c.done(1)
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
}

func TestSeriesStopsOnceThenKeptThenDeleted(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "tt2:1:5", viewed: time.Hour}) // being watched
	c.done(1)
	c.mustRun(t)
	c.expectControls(t, stopCtl(1))
	if r := c.row(t, hashN(1)); !r.seedDone.Valid {
		t.Fatal("seed_done_at not stored")
	}
	// Once: a stopped torrent is not active, so it is not stopped again.
	c.mustRun(t)
	c.expectControls(t, stopCtl(1))
	// 13 days later (the page forgot the torrent long ago): kept.
	c.clk.advance(13*24*time.Hour - time.Hour)
	c.hn.mu.Lock()
	c.hn.status = map[string]bool{}
	c.hn.mu.Unlock()
	statusBefore, _ := c.hn.calls()
	c.mustRun(t)
	c.expectControls(t, stopCtl(1))
	if n, _ := c.hn.calls(); n != statusBefore {
		t.Fatal("nCore was asked although there was nothing to do")
	}
	// 15 days after the last view: deleted, on the stored answer, because the
	// page does not say otherwise.
	c.clk.advance(2 * 24 * time.Hour)
	out := c.mustRun(t)
	c.expectControls(t, stopCtl(1), delCtl(1))
	if out.freed != 0 {
		t.Fatalf("freed %d slots: the stopped torrent held none", out.freed)
	}
	if n, _ := c.hn.calls(); n != statusBefore+1 {
		t.Fatalf("page reads for the delete = %d, want 1", n-statusBefore)
	}
}

func TestSeriesStopFailureKeepsTheTorrent(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "tt2:1:5", viewed: time.Hour})
	c.add(t, tor{n: 2, video: "tt3:1:1", added: 30 * 24 * time.Hour, viewed: 20 * 24 * time.Hour, seedDone: 1}) // would be deleted
	c.done(1)
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"stop_seeding": "INVALID_OPERATION"} })
	c.mustRun(t)
	got := c.tb.controlsDone()
	if slices.Contains(got, delCtl(1)) {
		t.Fatalf("a torrent whose stop failed was deleted: %q", got)
	}
	if !c.rowExists(t, 1) {
		t.Fatal("row dropped")
	}
	// The other one is a delete, unaffected.
	if !slices.Contains(got, delCtl(2)) {
		t.Fatalf("controls = %q", got)
	}
}

func TestStopSeedingSettingOff(t *testing.T) {
	c := newCleanupEnv(t)
	if _, err := c.db.Exec(`UPDATE configuration SET torbox_cleanup_stop_seeding_series = 0`); err != nil {
		t.Fatal(err)
	}
	c.add(t, tor{n: 1, video: "tt2:1:5", viewed: time.Hour})
	c.add(t, tor{n: 2, video: "tt2:1:6", added: 30 * 24 * time.Hour, viewed: 15 * 24 * time.Hour})
	c.done(1)
	c.done(2)
	c.mustRun(t)
	c.expectControls(t, delCtl(2)) // no stop for 1; the old one is still deleted
	if n, _ := c.hn.calls(); n != 1 {
		t.Fatalf("page reads = %d", n)
	}
}

func TestNullLastVideoFollowsTheSeriesRule(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "-", viewed: 13 * time.Hour}) // a film would be deleted now
	c.done(1)
	c.mustRun(t)
	c.expectControls(t, stopCtl(1))
	// An odd value is no film either.
	c.add(t, tor{n: 2, video: "garbage", viewed: 13 * time.Hour})
	c.done(2)
	c.mustRun(t)
	c.expectControls(t, stopCtl(1), stopCtl(2))
}

func TestForeignTorrentsAreNeverTouched(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, foreign: true, viewed: 40 * time.Hour})                    // old film
	c.add(t, tor{n: 2, foreign: true, video: "tt2:1:1", viewed: 400 * time.Hour}) // old series
	c.add(t, tor{n: 3, foreign: true, queued: true, added: 400 * time.Hour})      // old queue entry
	c.add(t, tor{n: 4, foreign: true, seedDone: time.Hour, viewed: 400 * time.Hour})
	// Not even a row: somebody else's torrent on the account.
	c.tb.put(apiTorrent{ID: 777, Hash: strings.ToUpper(hashN(7)), Name: "Foreign", DownloadFinished: true, Active: true})
	for n := 1; n <= 4; n++ {
		c.done(n)
	}
	c.mustRun(t)
	c.expectControls(t)
	if n, _ := c.hn.calls(); n != 0 {
		t.Fatal("nCore was asked: foreign torrents are no candidates")
	}
	if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("unnecessary = %v, %v", list, err)
	}
	res, err := c.store.DeleteUnnecessary(context.Background())
	if err != nil || len(res.Deleted) != 0 || len(c.tb.controlsDone()) != 0 {
		t.Fatalf("delete unnecessary = %+v, %v, %q", res, err, c.tb.controlsDone())
	}
	for n := 1; n <= 4; n++ {
		err := c.store.Delete(context.Background(), hashN(n))
		var he *httpx.Error
		if !errors.As(err, &he) || he.Status != 404 {
			t.Errorf("Delete(%d) = %v, want a 404", n, err)
		}
	}
	if err := c.store.Delete(context.Background(), hashN(7)); err == nil {
		t.Error("deleted a torrent without a row")
	}
	c.expectControls(t)
}

// A view arrives after the decision and before the delete.
func TestViewBetweenDecisionAndDeleteKeepsTheTorrent(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 13 * time.Hour})
	c.add(t, tor{n: 2, viewed: 13 * time.Hour})
	c.done(1)
	c.done(2)
	c.store.beforeStep = func(key string) {
		if key == hashN(1) {
			c.view(t, 1, time.Minute)
		}
	}
	out := c.mustRun(t)
	c.expectControls(t, delCtl(2))
	if len(out.deleted) != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	if !c.rowExists(t, 1) {
		t.Fatal("row dropped")
	}
}

func TestViewBetweenDecisionAndQueueDeleteKeepsTheEntry(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, queued: true, added: 30 * time.Hour})
	c.store.beforeStep = func(key string) { c.view(t, 1, time.Minute) }
	c.mustRun(t)
	c.expectControls(t)
}

func TestChangedSettingsApplyOnTheNextRun(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 13 * time.Hour})
	c.done(1)
	if _, err := c.db.Exec(`UPDATE configuration SET torbox_cleanup_film_keep_hours = 24`); err != nil {
		t.Fatal(err)
	}
	c.mustRun(t)
	c.expectControls(t)
	if _, err := c.db.Exec(`UPDATE configuration SET torbox_cleanup_film_keep_hours = 13`); err != nil {
		t.Fatal(err)
	}
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
	// Series days and queue hours too.
	c.add(t, tor{n: 2, video: "tt2:1:1", added: 5 * 24 * time.Hour, viewed: 3 * 24 * time.Hour, seedDone: 1})
	c.add(t, tor{n: 3, queued: true, added: 10 * time.Hour})
	if _, err := c.db.Exec(`UPDATE configuration SET torbox_cleanup_series_keep_days = 3, torbox_cleanup_queue_keep_hours = 10`); err != nil {
		t.Fatal(err)
	}
	c.mustRun(t)
	c.expectControls(t, delCtl(1), delCtl(2), "queue-delete:903")
}

func TestOutOfRangeSettingsStopTheRun(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 13 * time.Hour})
	c.done(1)
	if _, err := c.db.Exec(`UPDATE configuration SET torbox_cleanup_film_keep_hours = 0`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.run(t); err == nil {
		t.Fatal("want an error")
	}
	c.expectControls(t)
}

func TestNoTorboxOrNcoreCallUnlessTorboxAndEnabled(t *testing.T) {
	for name, set := range map[string]string{
		"target local":     `download_target = 'local'`,
		"cleanup disabled": `delete_after_hitnrun = 0`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, tor{n: 1, viewed: 40 * time.Hour})
			c.done(1)
			if _, err := c.db.Exec(`UPDATE configuration SET ` + set); err != nil {
				t.Fatal(err)
			}
			c.tb.mu.Lock()
			before := c.tb.requests
			c.tb.mu.Unlock()
			state, _, err := c.run(t)
			if err != nil || state == ran {
				t.Fatalf("state %v, err %v", state, err)
			}
			c.tb.mu.Lock()
			after := c.tb.requests
			c.tb.mu.Unlock()
			if after != before {
				t.Fatalf("%d TorBox requests", after-before)
			}
			if n, hashes := c.hn.calls(); n != 0 || len(hashes) != 0 {
				t.Fatal("nCore was asked")
			}
		})
	}
}

func TestNoCandidateNoNcoreCall(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: time.Hour, seedDone: time.Hour})                                  // film in use, known to be done
	c.add(t, tor{n: 2, added: time.Hour})                                                        // too young
	c.add(t, tor{n: 3, running: true})                                                           // running
	c.add(t, tor{n: 4, video: "tt2:1:1", seedDone: time.Hour, viewed: time.Hour, passive: true}) // series, stopped, in use
	c.add(t, tor{n: 5, foreign: true})
	c.add(t, tor{n: 6, queued: true, added: time.Hour})
	c.mustRun(t)
	if n, hashes := c.hn.calls(); n != 0 || len(hashes) != 0 {
		t.Fatalf("nCore was asked: %d, %v", n, hashes)
	}
	c.expectControls(t)
}

func TestNothingOnTheAccountNoCalls(t *testing.T) {
	c := newCleanupEnv(t)
	c.mustRun(t)
	c.tb.mu.Lock()
	n := c.tb.requests
	c.tb.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d TorBox requests for an addon without torrents", n)
	}
}

func TestOddTorboxListChangesNothing(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.done(1)
	for name, set := range map[string]func(*fakeTorbox){
		"list error":  func(f *fakeTorbox) { f.listErr = "RATE_LIMIT_EXCEEDED" },
		"queue error": func(f *fakeTorbox) { f.queueErr = "RATE_LIMIT_EXCEEDED" },
	} {
		c.tb.set(set)
		if _, _, err := c.run(t); err == nil {
			t.Errorf("%s: no error", name)
		}
		c.tb.set(func(f *fakeTorbox) { f.listErr, f.queueErr = "", "" })
	}
	c.expectControls(t)
}

func TestDeleteFailureKeepsTheRowAndIsReported(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.done(1)
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"delete": "SERVER_ERROR"} })
	out := c.mustRun(t)
	if len(out.deleted) != 0 || len(out.failed) != 1 || !c.rowExists(t, 1) {
		t.Fatalf("outcome = %+v", out)
	}
	// Not stored as freed, and not retried differently.
	if out.freed != 0 {
		t.Fatalf("freed = %d", out.freed)
	}
}

// --- freeing slots -----------------------------------------------------------

func TestFilmDeleteFreesASlotOnlyIfActive(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour, passive: true})
	c.add(t, tor{n: 2, viewed: 40 * time.Hour})
	c.done(1)
	c.done(2)
	out := c.mustRun(t)
	if len(out.deleted) != 2 || out.freed != 1 {
		t.Fatalf("outcome = %+v", out)
	}
}

// --- the queue ---------------------------------------------------------------

func TestQueueEntryOldAndNew(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, queued: true, added: 25 * time.Hour})
	c.add(t, tor{n: 2, queued: true, added: 23 * time.Hour})
	c.add(t, tor{n: 3, queued: true, added: 30 * time.Hour, viewed: 2 * time.Hour}) // asked for lately
	// The entry's own time counts as well, when readable.
	c.add(t, tor{n: 4, queued: true, added: 30 * time.Hour, queuedAt: c.clk.Now().Add(-time.Hour).UTC().Format(time.RFC3339)})
	c.add(t, tor{n: 5, queued: true, added: 30 * time.Hour, queuedAt: "not a date"}) // unreadable: the row decides
	out := c.mustRun(t)
	c.expectControls(t, "queue-delete:905", "queue-delete:901") // the longest known first
	if len(out.deleted) != 2 || out.freed != 0 {
		t.Fatalf("outcome = %+v", out)
	}
	if c.rowExists(t, 1) || !c.rowExists(t, 2) {
		t.Fatal("rows")
	}
	if n, _ := c.hn.calls(); n != 0 {
		t.Fatal("nCore was asked about queue entries")
	}
}

// A queued entry with no row, or a stale row, is never removed.
func TestQueueEntryWithoutRowIsKept(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: time.Hour}) // so there is a row at all
	c.tb.set(func(f *fakeTorbox) {
		f.queue = []apiQueued{{ID: 5, Hash: hashN(9), Name: "Other", CreatedAt: "2020-01-01T00:00:00Z"}}
	})
	c.mustRun(t)
	c.expectControls(t)
}

// --- who is a candidate: nCore ids -------------------------------------------

func TestSeedDoneIsStoredWhenFirstSeen(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "tt2:1:5", viewed: time.Hour})
	c.done(1)
	c.mustRun(t)
	r := c.row(t, hashN(1))
	if !r.seedDone.Valid || r.seedDone.Int64 != epoch.UnixMilli() {
		t.Fatalf("seed_done_at = %+v", r.seedDone)
	}
}

func TestMissingNcoreIDsAreResolvedByHash(t *testing.T) {
	c := newCleanupEnv(t)
	// Series, so that the rows stay after the run.
	c.add(t, tor{n: 1, video: "tt2:1:1", noNcore: true, viewed: time.Hour})
	c.add(t, tor{n: 2, video: "tt2:1:1", noNcore: true, viewed: time.Hour})
	c.add(t, tor{n: 3, video: "tt2:1:1", viewed: time.Hour}) // has its id
	// The page lists nine ids. They are fetched newest first, one after the
	// other, without the id that another torrent has, and the walk stops when
	// both torrents are found.
	c.hn.mu.Lock()
	for _, id := range []string{"99", "98", "97", "96", "95", "10000", ncoreN(1), ncoreN(2), ncoreN(3)} {
		c.hn.status[id] = false
	}
	c.hn.hashes = map[string]string{"10000": hashN(91), ncoreN(1): hashN(1), ncoreN(2): strings.ToUpper(hashN(2))}
	c.hn.hashErr["10000"] = errors.New("nCore is down for this one")
	c.hn.mu.Unlock()
	c.mustRun(t)
	if _, calls := c.hn.calls(); !slices.Equal(calls, []string{"10000", ncoreN(2), ncoreN(1)}) {
		t.Fatalf("calls = %v", calls)
	}
	for n, want := range map[int]string{1: ncoreN(1), 2: ncoreN(2), 3: ncoreN(3)} {
		if got := c.row(t, hashN(n)).ncoreID.String; got != want {
			t.Errorf("row %d: nCore id %q, want %q", n, got, want)
		}
	}
	c.expectControls(t, stopCtl(1), stopCtl(2), stopCtl(3))
	// Nobody lacks an id now: nothing is fetched again.
	c.mustRun(t)
	if _, calls := c.hn.calls(); len(calls) != 3 {
		t.Fatalf("a second run fetched again: %v", calls)
	}
}

func TestNoNcoreIDFetchWhenNobodyLacksOne(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.done(1)
	c.mustRun(t)
	if _, calls := c.hn.calls(); len(calls) != 0 {
		t.Fatalf("fetched %v", calls)
	}
}

func TestUnresolvedNcoreIDMeansNotDone(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, noNcore: true, viewed: 40 * time.Hour})
	c.hn.mu.Lock()
	c.hn.status["77"] = false
	c.hn.hashes["77"] = hashN(99)
	c.hn.mu.Unlock()
	c.mustRun(t)
	c.expectControls(t)
	// The id was tried; it is not fetched again, so the torrent stays.
	c.mustRun(t)
	if _, calls := c.hn.calls(); len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
	c.expectControls(t)
}

func TestResolvedNcoreIDDecides(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, noNcore: true, viewed: 40 * time.Hour})
	c.hn.mu.Lock()
	c.hn.status["77"] = true // still owes
	c.hn.hashes["77"] = hashN(1)
	c.hn.mu.Unlock()
	c.mustRun(t)
	c.expectControls(t)
	if r := c.row(t, hashN(1)); r.ncoreID.String != "77" {
		t.Fatalf("ncore id = %+v", r.ncoreID)
	}
	c.done(1)
	c.hn.mu.Lock()
	c.hn.status["77"] = false
	c.hn.mu.Unlock()
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
	if _, calls := c.hn.calls(); len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
}

// --- the admin API -----------------------------------------------------------

func TestUnnecessaryListsWhatTheCleanupWouldDelete(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, viewed: time.Hour})
	c.add(t, tor{n: 3, video: "tt2:1:1", viewed: time.Hour}) // stopped, not deleted
	c.add(t, tor{n: 4, queued: true, added: 30 * time.Hour})
	for n := 1; n <= 3; n++ {
		c.done(n)
	}
	list, err := c.store.Unnecessary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range list {
		got = append(got, u.InfoHash)
	}
	slices.Sort(got)
	if want := []string{hashN(1), hashN(4)}; !slices.Equal(got, want) {
		t.Fatalf("list = %v, want %v", got, want)
	}
	c.expectControls(t)
	if r := c.row(t, hashN(3)); r.seedDone.Valid {
		t.Fatal("a list changed the seeding state")
	}
}

func TestUnnecessaryIsEmptyForLocalTarget(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	if _, err := c.db.Exec(`UPDATE configuration SET download_target = 'local'`); err != nil {
		t.Fatal(err)
	}
	c.tb.mu.Lock()
	before := c.tb.requests
	c.tb.mu.Unlock()
	if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != 0 || list == nil {
		t.Fatalf("list = %#v, %v", list, err)
	}
	c.tb.mu.Lock()
	defer c.tb.mu.Unlock()
	if c.tb.requests != before {
		t.Fatal("TorBox was asked")
	}
}

func TestDeleteUnnecessaryDeletesButStopsNothing(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 3, video: "tt2:1:1", viewed: time.Hour})
	c.add(t, tor{n: 4, queued: true, added: 30 * time.Hour})
	c.done(1)
	c.done(3)
	// Works whatever the hit'n'run switch says.
	if _, err := c.db.Exec(`UPDATE configuration SET delete_after_hitnrun = 0`); err != nil {
		t.Fatal(err)
	}
	res, err := c.store.DeleteUnnecessary(context.Background())
	if err != nil || len(res.Deleted) != 2 || len(res.Failed) != 0 {
		t.Fatalf("got %+v, %v", res, err)
	}
	c.expectControls(t, delCtl(1), "queue-delete:904")
}

func TestDeleteOneIgnoresTheSeedingRules(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: time.Minute}) // owes seeding, in use
	c.add(t, tor{n: 2, queued: true, added: time.Hour})
	c.owes(1)
	if err := c.store.Delete(context.Background(), strings.ToUpper(hashN(1))); err != nil {
		t.Fatal(err)
	}
	if err := c.store.Delete(context.Background(), hashN(2)); err != nil {
		t.Fatal(err)
	}
	c.expectControls(t, delCtl(1), "queue-delete:902")
	if c.rowExists(t, 1) || c.rowExists(t, 2) {
		t.Fatal("rows stay")
	}
	// Gone from TorBox already: a 404, and nothing is sent.
	c.insertRow(t, hashN(3), 103, 1000, 1)
	var he *httpx.Error
	if err := c.store.Delete(context.Background(), hashN(3)); !errors.As(err, &he) || he.Status != 404 {
		t.Fatalf("err = %v", err)
	}
	c.expectControls(t, delCtl(1), "queue-delete:902")
}

// --- logs --------------------------------------------------------------------

func TestCleanupLogsNameAndRuleNeverTheKey(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, video: "tt2:1:1", viewed: time.Hour})
	c.done(1)
	c.done(2)
	c.mustRun(t)
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	for _, want := range []string{`Deleted TorBox torrent`, `name=Torrent.1`, `rule="film past its hit'n'run, not requested for 12 hours"`,
		`Stopped seeding TorBox torrent`, `name=Torrent.2`, `rule="series past its hit'n'run: stop seeding"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, apiKey) || strings.Contains(logs, "http") {
		t.Errorf("log leaks a key or URL:\n%s", logs)
	}
}

// --- starting queued torrents ------------------------------------------------

func (c cenv) cleanup() *Cleanup {
	cl := newCleanup(c.store)
	cl.slotWait = 0
	return cl
}

// click is a play request that finds torrent n queued, and the run it causes.
func (c cenv) click(cl *Cleanup, n int) {
	cl.OnQueued(hashN(n), c.clk.Now())
	cl.job(context.Background())
}

func (c cenv) setSlots(n int) { c.tb.set(func(f *fakeTorbox) { f.slots = &n }) }

func (c cenv) queueLen() int {
	c.tb.mu.Lock()
	defer c.tb.mu.Unlock()
	return len(c.tb.queue)
}

func TestClickedEntryStartsInTheFreedSlot(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.done(1)
	c.click(c.cleanup(), 2)
	c.expectControls(t, delCtl(1), "queue-start:902")
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

// The addon cannot see how many slots are free, so TorBox is asked even when
// the run freed none.
func TestClickedEntryIsTriedWithoutAFreedSlot(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.owes(1)
	c.click(c.cleanup(), 2)
	c.expectControls(t, "queue-start:902")
}

// The slot comes free in an hourly run, long after the click.
func TestClickedEntryIsStartedByALaterRun(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Hour, viewed: time.Minute}) // nobody clicked it since the start
	c.spendPause(t, 2)
	c.owes(1)
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectControls(t, "queue-start:902")
	c.clk.advance(time.Hour)
	c.done(1)
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902", delCtl(1), "queue-start:902")
	// Started, so it is forgotten; entry 3 is never started.
	c.setSlots(9)
	c.clk.advance(time.Hour)
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902", delCtl(1), "queue-start:902")
	if c.queueLen() != 1 || len(cl.wanted) != 0 {
		t.Fatalf("queue %d, wanted %v", c.queueLen(), cl.wanted)
	}
}

func TestRefusedStartIsLoggedAndTriedAgain(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.done(1)
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"queue-start": "ACTIVE_LIMIT"} })
	cl := c.cleanup()
	c.click(cl, 2)
	// The freed slot may only be late, so the start is tried three times.
	refused := []string{delCtl(1), "queue-start:902", "queue-start:902", "queue-start:902"}
	c.expectControls(t, refused...)
	if c.queueLen() != 1 {
		t.Fatal("the entry left the queue")
	}
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	if !strings.Contains(logs, "stays queued") {
		t.Fatalf("log: %s", logs)
	}
	// TorBox has released the slot by now.
	c.tb.set(func(f *fakeTorbox) { f.controlErr = nil })
	c.clk.advance(time.Minute)
	c.click(cl, 2)
	c.expectControls(t, append(refused, "queue-start:902")...)
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

// Another refusal than full slots is no reason to give up either, nor to skip
// the other entries.
func TestStartRefusedForAnotherReasonIsTriedAgain(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, queued: true, added: time.Hour})
	c.add(t, tor{n: 2, queued: true, added: time.Hour})
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"queue-start": "DATABASE_ERROR"} })
	cl := c.cleanup()
	c.click(cl, 1)
	c.clk.advance(time.Second)
	c.click(cl, 2)
	c.expectControls(t, "queue-start:901", "queue-start:902", "queue-start:901")
	c.tb.set(func(f *fakeTorbox) { f.controlErr = nil })
	cl.job(context.Background())
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

func TestNewestClickIsStartedFirst(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Hour, viewed: time.Minute})
	cl := c.cleanup()
	for _, n := range []int{2, 3, 2} { // 2 is clicked again, within the throttle
		cl.OnQueued(hashN(n), c.clk.Now())
		c.clk.advance(time.Second)
	}
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902", "queue-start:903") // the second is refused
	if c.queueLen() != 1 {
		t.Fatalf("queue = %d", c.queueLen())
	}
	// With the slots full the others are not tried.
	c.add(t, tor{n: 4, queued: true, added: time.Hour, viewed: time.Minute})
	c.click(cl, 4)
	c.expectControls(t, "queue-start:902", "queue-start:903", "queue-start:904")
}

// The nCore lookups of a cleanup can take minutes. Once TorBox has refused a
// start, the addon knows how many torrents fill the slots, and starts a clicked
// entry before the cleanup when fewer are active.
func TestClickedEntryStartsBeforeTheCleanupWhenASlotIsFree(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 5, viewed: time.Minute})
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.spendPause(t, 2)
	c.owes(1)
	cl := c.cleanup()
	c.click(cl, 2) // refused
	c.expectControls(t, "queue-start:902")
	// Torrent 5 stops seeding by itself; torrent 1 can go.
	c.tb.set(func(f *fakeTorbox) { tr := f.torrents[105]; tr.Active = false; f.torrents[105] = tr })
	c.done(1)
	var during []string
	c.hn.afterStatus = func() { during = c.tb.controlsDone() }
	c.clk.advance(time.Minute)
	c.click(cl, 2)
	if !slices.Equal(during, []string{"queue-start:902", "queue-start:902"}) {
		t.Fatalf("before nCore was read, TorBox had been asked %q", during)
	}
	c.expectControls(t, "queue-start:902", "queue-start:902", delCtl(1))
}

// Every start that TorBox may have carried out is sent once per run, also when
// the player asks again meanwhile and the queue still lists the entry.
func TestEntryIsStartedOncePerRun(t *testing.T) {
	for name, startErr := range map[string]string{"started": "", "unclear": "DATABASE_ERROR"} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.setSlots(1)
			c.add(t, tor{n: 1, viewed: 40 * time.Hour})
			c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
			c.spendPause(t, 2)
			c.owes(1)
			cl := c.cleanup()
			c.click(cl, 2) // refused: the slot is taken
			c.expectControls(t, "queue-start:902")
			c.setSlots(9)
			c.tb.set(func(f *fakeTorbox) {
				tr := f.torrents[101]
				tr.Active = false
				f.torrents[101] = tr
				if startErr != "" {
					f.controlErr = map[string]string{"queue-start": startErr}
				}
			})
			c.done(1)
			c.hn.afterStatus = func() {
				cl.OnQueued(hashN(2), c.clk.Now())
				c.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{{ID: 902, Hash: hashN(2), Name: "Torrent.2"}} })
			}
			c.clk.advance(time.Minute)
			cl.job(context.Background())
			c.expectControls(t, "queue-start:902", "queue-start:902", delCtl(1))
		})
	}
}

// The count of active torrents can be wrong about the slots (they may be taken
// by other downloads). The refused entry is asked for once more after the
// cleanup: a slot may have come free since.
func TestRefusedEarlyStartIsRepeatedAfterTheCleanup(t *testing.T) {
	for name, frees := range map[string]bool{"slot freed": true, "none freed": false} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.setSlots(2)
			c.add(t, tor{n: 1, viewed: 40 * time.Hour})
			c.add(t, tor{n: 5, viewed: time.Minute})
			c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
			c.spendPause(t, 2)
			c.owes(1)
			cl := c.cleanup()
			c.click(cl, 2)
			want := []string{"queue-start:902"}
			c.expectControls(t, want...)
			c.setSlots(1) // something that is no torrent took the other slot
			c.tb.set(func(f *fakeTorbox) { tr := f.torrents[105]; tr.Active = false; f.torrents[105] = tr })
			want = append(want, "queue-start:902") // early, refused
			if frees {
				c.done(1)
				want = append(want, delCtl(1))
			}
			want = append(want, "queue-start:902")
			c.clk.advance(time.Minute)
			c.click(cl, 2)
			c.expectControls(t, want...)
			// It has learned: the next run does not ask early.
			c.hn.afterStatus = func() {
				if got := c.tb.controlsDone(); !slices.Equal(got, want) {
					t.Errorf("asked early again: %q", got)
				}
			}
			c.clk.advance(time.Minute)
			c.click(cl, 2)
		})
	}
}

// A canceled play is finished late: its torrent was still asked for before the
// one clicked meanwhile.
func TestLateReportOfAnOlderClickComesSecond(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Hour, viewed: time.Minute})
	cl := c.cleanup()
	older := c.clk.Now()
	c.clk.advance(time.Minute)
	cl.OnQueued(hashN(3), c.clk.Now())
	cl.OnQueued(hashN(2), older)
	cl.OnQueued(hashN(3), older) // and never moves a click back
	cl.job(context.Background())
	c.expectControls(t, "queue-start:903", "queue-start:902")
}

// Neither nCore nor a setting out of range keeps a click from being tried.
func TestClickedEntryIsTriedWhenTheCleanupFails(t *testing.T) {
	for name, set := range map[string]func(c cenv){
		"nCore down":           func(c cenv) { c.hn.statusErr = errors.New("down") },
		"setting out of range": func(c cenv) { c.mustExec(t, `UPDATE configuration SET torbox_cleanup_queue_keep_hours = 0`) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, tor{n: 1, viewed: 40 * time.Hour})
			c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
			set(c)
			c.click(c.cleanup(), 2)
			c.expectControls(t, "queue-start:902")
		})
	}
}

func TestClickIsForgottenAfterTheQueuePeriod(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(0)
	c.mustExec(t, `UPDATE configuration SET torbox_cleanup_queue_keep_hours = 5, delete_after_hitnrun = 0`)
	c.add(t, tor{n: 2, queued: true, added: time.Hour})
	cl := c.cleanup()
	c.click(cl, 2)
	c.clk.advance(5*time.Hour - time.Second)
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902", "queue-start:902")
	c.clk.advance(time.Second)
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902", "queue-start:902")
	if len(cl.wanted) != 0 {
		t.Fatalf("wanted = %v", cl.wanted)
	}
}

// The queue list can lag behind the upload, so an entry that is not there says
// nothing until the click is 5 minutes old.
func TestClickOutlivesALaggingQueueList(t *testing.T) {
	c := newCleanupEnv(t)
	cl := c.cleanup()
	c.click(cl, 2) // not listed yet
	c.clk.advance(5*time.Minute - time.Second)
	cl.job(context.Background())
	c.expectControls(t)
	c.add(t, tor{n: 2, queued: true, added: 5 * time.Minute, viewed: 5 * time.Minute})
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902")
}

func TestClickIsForgottenWhenTheEntryIsGone(t *testing.T) {
	c := newCleanupEnv(t)
	cl := c.cleanup()
	c.click(cl, 2) // nothing queued
	if len(cl.wanted) != 1 {
		t.Fatalf("forgotten at once: %v", cl.wanted)
	}
	c.clk.advance(5 * time.Minute)
	cl.job(context.Background())
	c.expectControls(t)
	if len(cl.wanted) != 0 {
		t.Fatalf("wanted = %v", cl.wanted)
	}
}

// A queue that cannot be read says nothing about the entry.
func TestClickSurvivesAQueueError(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 2, queued: true, added: time.Hour, viewed: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.queueErr = "RATE_LIMIT_EXCEEDED" })
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectControls(t)
	c.tb.set(func(f *fakeTorbox) { f.queueErr = "" })
	cl.job(context.Background())
	c.expectControls(t, "queue-start:902")
}

func TestRememberedClicksAreBounded(t *testing.T) {
	c := newCleanupEnv(t)
	cl := c.cleanup()
	for n := range maxWanted + 10 {
		cl.OnQueued(hashN(n), c.clk.Now())
		c.clk.advance(time.Second)
	}
	if len(cl.wanted) != maxWanted {
		t.Fatalf("%d clicks remembered, want %d", len(cl.wanted), maxWanted)
	}
	if _, ok := cl.wanted[hashN(9)]; ok {
		t.Fatal("the oldest click was kept")
	}
	if _, ok := cl.wanted[hashN(maxWanted+9)]; !ok {
		t.Fatal("the newest click was dropped")
	}
}

func TestQueuedPlayWithCleanupOffStillStarts(t *testing.T) {
	c := newCleanupEnv(t)
	c.mustExec(t, `UPDATE configuration SET delete_after_hitnrun = 0`)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour}) // would be deleted if it ran
	c.add(t, tor{n: 2, queued: true, added: 40 * time.Hour})
	c.done(1)
	c.click(c.cleanup(), 2)
	c.expectControls(t, "queue-start:902")
	if n, _ := c.hn.calls(); n != 0 {
		t.Fatal("nCore was asked")
	}
}

func TestQueuedPlayWithLocalTargetDoesNothing(t *testing.T) {
	c := newCleanupEnv(t)
	c.mustExec(t, `UPDATE configuration SET download_target = 'local'`)
	c.add(t, tor{n: 2, queued: true, added: time.Hour})
	c.tb.mu.Lock()
	before := c.tb.requests
	c.tb.mu.Unlock()
	c.click(c.cleanup(), 2)
	c.tb.mu.Lock()
	defer c.tb.mu.Unlock()
	if c.tb.requests != before {
		t.Fatal("TorBox was asked")
	}
}

func TestOnQueuedIsThrottledPerHash(t *testing.T) {
	c := newCleanupEnv(t)
	cl := c.cleanup()
	// triggered reports, and clears, a pending run.
	triggered := func() bool {
		select {
		case <-cl.r.wake:
			return true
		default:
			return false
		}
	}
	cl.OnQueued(hashN(1), c.clk.Now())
	if !triggered() {
		t.Fatal("no run for a queued play")
	}
	cl.OnQueued(hashN(1), c.clk.Now())
	if triggered() {
		t.Fatal("a second run for the same torrent")
	}
	cl.OnQueued(hashN(2), c.clk.Now())
	if !triggered() {
		t.Fatal("no run for another torrent")
	}
	c.clk.advance(59 * time.Second)
	cl.OnQueued(hashN(1), c.clk.Now())
	if triggered() {
		t.Fatal("a run inside the minute")
	}
	c.clk.advance(2 * time.Second)
	cl.OnQueued(hashN(1), c.clk.Now())
	if !triggered() {
		t.Fatal("no run after the minute")
	}
}

// --- the runner --------------------------------------------------------------

func TestRunnerRunsAtStartAndCoalescesTriggers(t *testing.T) {
	var (
		mu      sync.Mutex
		runs    int
		active  int
		maxSeen int
	)
	started := make(chan struct{}, 10)
	release := make(chan struct{})
	r := newRunner(func(context.Context) {
		mu.Lock()
		active++
		maxSeen = max(maxSeen, active)
		runs++
		n := runs
		mu.Unlock()
		started <- struct{}{}
		if n == 1 {
			<-release
		}
		mu.Lock()
		active--
		mu.Unlock()
	}, time.Hour)
	r.start(context.Background())
	defer func() { <-r.stop() }()
	<-started // the first run, at startup
	for range 20 {
		r.trigger()
	}
	close(release)
	<-started // exactly one more
	select {
	case <-started:
		t.Fatal("a third run")
	case <-time.After(150 * time.Millisecond):
	}
	mu.Lock()
	defer mu.Unlock()
	if runs != 2 || maxSeen != 1 {
		t.Fatalf("runs = %d, overlap %d", runs, maxSeen)
	}
}

func TestRunnerRunsEveryInterval(t *testing.T) {
	var n int
	var mu sync.Mutex
	r := newRunner(func(context.Context) { mu.Lock(); n++; mu.Unlock() }, 20*time.Millisecond)
	r.start(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		got := n
		mu.Unlock()
		if got >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d runs", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	<-r.stop()
}

func TestRunnerSurvivesAPanic(t *testing.T) {
	var n int
	var mu sync.Mutex
	done := make(chan struct{})
	first := make(chan struct{})
	r := newRunner(func(context.Context) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		if k == 1 {
			close(first)
			panic("boom")
		}
		close(done)
	}, time.Hour)
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	r.start(context.Background())
	<-first
	r.trigger()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the runner died with the panic")
	}
	<-r.stop()
}

func TestStopDuringARunEndsItCleanly(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.done(1)
	c.tb.set(func(f *fakeTorbox) { f.blockList, f.listStarted = true, make(chan struct{}, 1) })
	cl := c.store.StartCleanup(context.Background())
	select {
	case <-c.tb.listStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the startup run never listed the account")
	}
	stopped := cl.Stop()
	select {
	case <-stopped.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not end after Stop")
	}
	c.expectControls(t)
	// Triggers after Stop are harmless.
	cl.OnQueued(hashN(1), c.clk.Now())
	// A DB that closes right after Stop is not touched by a straggler.
	if err := c.db.Ping(); err != nil {
		t.Fatal(err)
	}
}

func TestStartupRunCleansUp(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.done(1)
	cl := c.store.StartCleanup(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for len(c.tb.controlsDone()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the startup run did not clean up")
		}
		time.Sleep(5 * time.Millisecond)
	}
	<-cl.Stop().Done()
	c.expectControls(t, delCtl(1))
}

// --- the admin list ----------------------------------------------------------

func TestStatsStatesQueueAndLastPlayed(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "tt2:3:4", viewed: 3 * time.Hour})                        // seeding
	c.add(t, tor{n: 2, passive: true, viewed: 100 * time.Hour, added: 200 * time.Hour}) // finished
	c.add(t, tor{n: 3, running: true, video: "-"})                                      // downloading
	c.add(t, tor{n: 4, queued: true, added: time.Hour})                                 // queued
	c.add(t, tor{n: 5, foreign: true})                                                  // not listed
	c.add(t, tor{n: 6, viewed: 100 * time.Hour})                                        // a view before it was added
	c.tb.put(apiTorrent{ID: 107, Hash: hashN(7), Name: "Failed.One", DownloadState: "failed (x)"})
	c.insertRow(t, hashN(7), 107, c.clk.Now().Add(-time.Hour).UnixMilli(), 1)
	c.tb.put(apiTorrent{ID: 108, Hash: hashN(8), Name: "Gone", DownloadFinished: true})
	c.tb.mu.Lock()
	delete(c.tb.torrents, 108)
	c.tb.mu.Unlock()
	c.insertRow(t, hashN(8), 108, 1, 1) // gone from TorBox: not listed

	got, err := c.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	type view struct {
		state, video string
		playedAgo    time.Duration
	}
	want := map[string]view{
		hashN(1): {"seeding", "tt2:3:4", 3 * time.Hour},
		hashN(2): {"finished", "tt1", 100 * time.Hour},
		hashN(3): {"downloading", "", 0},
		hashN(4): {"queued", "tt1", 0},
		hashN(6): {"seeding", "tt1", 0},
		hashN(7): {"failed", "", 0},
	}
	if len(got) != len(want) {
		t.Fatalf("listed %d torrents: %+v", len(got), got)
	}
	for _, sum := range got {
		w, ok := want[sum.InfoHash]
		if !ok {
			t.Errorf("listed %s", sum.InfoHash)
			continue
		}
		var played int64
		if w.playedAgo > 0 {
			played = c.clk.Now().Add(-w.playedAgo).UnixMilli()
		}
		if sum.State != w.state || sum.LastVideoID != w.video || sum.LastPlayedAt != played || sum.Source != "torbox" || sum.Name == "" {
			t.Errorf("%s = %+v, want %+v", sum.InfoHash, sum, w)
		}
	}
	// Most recently added first.
	for i := 1; i < len(got); i++ {
		a, b := c.row(t, got[i-1].InfoHash), c.row(t, got[i].InfoHash)
		if a.createdAt < b.createdAt {
			t.Errorf("not ordered by time added")
		}
	}
}

func TestStatsQueueErrorFails(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 1, 1000)
	e.tb.set(func(f *fakeTorbox) { f.queueErr = "RATE_LIMIT_EXCEEDED" })
	if _, err := e.store.Stats(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}
