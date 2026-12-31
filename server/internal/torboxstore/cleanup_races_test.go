package torboxstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
)

// --- a row that is about another copy than the one on TorBox -----------------

// The addon's copy went away (expired, or removed by hand) and the owner added
// the same torrent by hand. The row is stale then, whatever nCore says.
func TestAnotherCopyIsNeverTouched(t *testing.T) {
	const month = 30 * 24 * time.Hour
	for name, s := range map[string]tor{
		"film, stale '-' on the page": {n: 1, added: month, viewed: month},
		"film stored as done":         {n: 1, added: month, viewed: month, seedDone: 10 * 24 * time.Hour},
		"series to stop":              {n: 1, added: month, viewed: time.Hour, video: "tt2:1:1", seedDone: time.Hour},
		"series to delete":            {n: 1, added: month, viewed: month, video: "tt2:1:1", seedDone: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, s)
			c.done(1)
			c.tb.set(func(f *fakeTorbox) {
				byHand := f.torrents[101]
				byHand.ID = 5555
				f.torrents = map[int64]apiTorrent{5555: byHand}
			})
			if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != 0 {
				t.Errorf("unnecessary = %v, %v", list, err)
			}
			if list, err := c.store.Stats(context.Background()); err != nil || len(list) != 0 {
				t.Errorf("listed as the addon's: %v, %v", list, err)
			}
			var he *httpx.Error
			if err := c.store.Delete(context.Background(), hashN(1)); !errors.As(err, &he) || he.Status != 404 {
				t.Errorf("Delete = %v, want a 404", err)
			}
			c.mustRun(t)
			c.expectControls(t)
			if r := c.row(t, hashN(1)); r.added != 0 || r.id != 5555 || r.seedDone.Valid {
				t.Errorf("row = %+v, want it given up", r)
			}
		})
	}
}

func TestQueueEntryOfAnotherCopyIsKept(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, added: 60 * 24 * time.Hour, queued: true, queuedAt: c.clk.Now().Add(-25 * time.Hour).Format(time.RFC3339)})
	c.mustExec(t, `UPDATE torbox_torrents SET torbox_id = 101`) // the row's torrent was active once
	c.mustRun(t)
	var he *httpx.Error
	if err := c.store.Delete(context.Background(), hashN(1)); !errors.As(err, &he) || he.Status != 404 {
		t.Errorf("Delete = %v, want a 404", err)
	}
	if list, err := c.store.Stats(context.Background()); err != nil || len(list) != 0 {
		t.Errorf("listed as the addon's: %v, %v", list, err)
	}
	c.expectControls(t)
}

// --- the 24 hours ------------------------------------------------------------

// Clicked 40 h ago, again 13 h ago, and started by TorBox only lately: its age
// counts from the first run that sees it started.
func TestStartedQueueEntryIsYoung(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, added: 40 * time.Hour, viewed: 13 * time.Hour, noID: true})
	c.done(1)
	if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("unnecessary = %v, %v", list, err)
	}
	if r := c.row(t, hashN(1)); r.id != 0 {
		t.Fatal("a list changed the row")
	}
	c.mustRun(t)
	c.expectControls(t)
	if r := c.row(t, hashN(1)); r.id != 101 || r.added != 1 || r.createdAt != epoch.UnixMilli() {
		t.Fatalf("row = %+v", r)
	}
	c.clk.advance(24*time.Hour - time.Second)
	c.mustRun(t)
	c.expectControls(t)
	c.clk.advance(time.Second)
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
}

func TestTorboxTimesCountForTheAge(t *testing.T) {
	ago := func(d time.Duration) string { return epoch.Add(-d).Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		created, cached any
		deleted         bool
	}{
		"none":               {nil, nil, true},
		"old":                {ago(50 * time.Hour), ago(30 * time.Hour), true},
		"old, no zone":       {"2026-12-01T10:00:00.123456", nil, true},
		"created lately":     {ago(23 * time.Hour), nil, false},
		"cached lately":      {ago(50 * time.Hour), ago(23 * time.Hour), false},
		"created unreadable": {"yesterday", ago(50 * time.Hour), false},
		"cached unreadable":  {ago(50 * time.Hour), "", false},
		"created no string":  {12, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, tor{n: 1, createdAt: tc.created, cachedAt: tc.cached})
			c.done(1)
			c.mustRun(t)
			if tc.deleted {
				c.expectControls(t, delCtl(1))
			} else {
				c.expectControls(t)
			}
		})
	}
}

// With the clock wrong when the torrent was added, the row looks years old.
func TestWrongClockWhenAddedDoesNotMakeItOld(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, added: 20 * 365 * 24 * time.Hour, createdAt: epoch.Add(-time.Hour).Format(time.RFC3339)})
	c.add(t, tor{n: 2, added: 20 * 365 * 24 * time.Hour, video: "tt2:1:1", passive: true, createdAt: epoch.Add(-48 * time.Hour).Format(time.RFC3339)})
	c.done(1)
	c.done(2)
	c.mustRun(t)
	c.expectControls(t)
}

// --- a play uploads the torrent again during a run ---------------------------

// ownReal adds the torrent the fake nCore serves, as the addon's torrent 7,
// and lets the next upload get id 50.
func (c cenv) ownReal(t *testing.T, video string, seedDone bool) {
	t.Helper()
	old := c.clk.Now().Add(-48 * time.Hour).UnixMilli()
	c.mustExec(t, `INSERT INTO torbox_torrents (info_hash, torbox_id, created_at, ncore_id, last_video_id, added_by_addon) VALUES (?, 7, ?, ?, ?, 1)`,
		infoHash, old, sourceID, video)
	if seedDone {
		c.mustExec(t, `UPDATE torbox_torrents SET seed_done_at = ?`, old)
	}
	c.tb.put(apiTorrent{ID: 7, Hash: strings.ToUpper(infoHash), Name: "Old", DownloadFinished: true, Active: true})
	c.tb.set(func(f *fakeTorbox) { f.nextID = 50 })
}

// replay removes torrent 7 from TorBox and plays it, which uploads it again.
func (c cenv) replay(t *testing.T) {
	t.Helper()
	c.tb.set(func(f *fakeTorbox) { delete(f.torrents, 7) })
	if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
		t.Error(err)
	}
}

func TestDoneOfTheOldCopyIsNotStoredForTheNewOne(t *testing.T) {
	c := newCleanupEnv(t)
	c.ownReal(t, "tt1", false)
	c.hn.status[sourceID] = false
	c.hn.afterStatus = func() { c.replay(t) }
	c.mustRun(t)
	c.expectControls(t)
	if r := c.row(t, infoHash); r.id != 50 || r.seedDone.Valid {
		t.Fatalf("row = %+v", r)
	}
}

func TestStepForTheOldCopyIsDropped(t *testing.T) {
	for _, video := range []string{"tt1", "tt2:1:1"} { // a delete, a stop
		c := newCleanupEnv(t)
		c.ownReal(t, video, true)
		c.store.beforeStep = func(string) { c.replay(t) }
		c.mustRun(t)
		c.expectControls(t)
		if r := c.row(t, infoHash); r.id != 50 || r.added != 1 {
			t.Fatalf("row = %+v", r)
		}
	}
}

// The last word before a stop or a delete is the stored "done".
func TestStepNeedsTheStoredDone(t *testing.T) {
	for _, s := range []tor{
		{n: 1, viewed: 40 * time.Hour, seedDone: time.Hour},
		{n: 1, video: "tt2:1:1", viewed: time.Hour, seedDone: time.Hour},
	} {
		c := newCleanupEnv(t)
		c.add(t, s)
		c.done(1)
		c.store.beforeStep = func(string) { c.mustExec(t, `UPDATE torbox_torrents SET seed_done_at = NULL`) }
		c.mustRun(t)
		c.expectControls(t)
	}
}

// Queue entries have no stored "done" that a new upload would clear.
func TestQueueStepForAnOldUploadIsDropped(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, queued: true})
	c.store.beforeStep = func(string) {
		c.mustExec(t, `UPDATE torbox_torrents SET created_at = created_at + 1`)
	}
	c.mustRun(t)
	c.expectControls(t)
	if !c.row(t, hashN(1)).found {
		t.Fatal("the row is gone")
	}
}

// A play uploaded the torrent again after the cleanup had read the old row.
func TestStaleRelinkChangesNothing(t *testing.T) {
	ctx := context.Background()
	c := newCleanupEnv(t)
	c.ownReal(t, "tt1", true)
	old, err := c.store.readMapping(ctx, infoHash)
	if err != nil {
		t.Fatal(err)
	}
	c.replay(t)
	want := c.row(t, infoHash)
	for name, m := range map[string]mapping{
		"other id":         old,
		"other created_at": {id: want.id, created: old.created},
	} {
		if err := c.store.relink(ctx, infoHash, m.id, m.created, 99); err != nil {
			t.Fatal(err)
		}
		if got := c.row(t, infoHash); got != want {
			t.Errorf("%s: row = %+v, want %+v", name, got, want)
		}
	}
}

func TestReuploadDuringTheDeleteKeepsItsRow(t *testing.T) {
	remove := map[string]func(c cenv) error{
		"cleanup": func(c cenv) error { _, _, err := c.store.runCleanup(context.Background()); return err },
		"admin":   func(c cenv) error { return c.store.Delete(context.Background(), infoHash) },
	}
	for name, run := range remove {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.ownReal(t, "tt1", true)
			c.tb.set(func(f *fakeTorbox) { f.afterControl = func() { c.replay(t) } })
			if err := run(c); err != nil {
				t.Fatal(err)
			}
			c.expectControls(t, "delete:7")
			if r := c.row(t, infoHash); !r.found || r.id != 50 || r.added != 1 {
				t.Fatalf("row = %+v", r)
			}
		})
	}
}

// --- done seeding ------------------------------------------------------------

// "-" is stored when it is first seen, also for a torrent there is nothing to
// do for yet: the page drops old torrents.
func TestDoneIsStoredWithoutAStep(t *testing.T) {
	for name, s := range map[string]tor{
		"series, stopping is off":           {n: 1, video: "tt2:1:1", viewed: time.Hour},
		"series that TorBox stopped itself": {n: 1, video: "tt2:1:1", viewed: time.Hour, passive: true},
		"film in use":                       {n: 1, viewed: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.mustExec(t, `UPDATE configuration SET torbox_cleanup_stop_seeding_series = 0`)
			c.add(t, s)
			c.done(1)
			c.mustRun(t)
			c.expectControls(t)
			if r := c.row(t, hashN(1)); r.seedDone.Int64 != epoch.UnixMilli() {
				t.Fatalf("seed_done_at = %+v", r.seedDone)
			}
			// The page drops it; it is deleted when its time has come.
			c.hn.mu.Lock()
			clear(c.hn.status)
			c.hn.mu.Unlock()
			c.clk.advance(15 * 24 * time.Hour)
			c.mustRun(t)
			c.expectControls(t, delCtl(1))
		})
	}
}

func TestOwingNowClearsAStoredDone(t *testing.T) {
	for name, s := range map[string]tor{
		"film":           {n: 1, viewed: 40 * time.Hour, seedDone: time.Hour},
		"series to stop": {n: 1, video: "tt2:1:1", viewed: time.Hour, seedDone: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, s)
			c.owes(1)
			if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != 0 {
				t.Fatalf("the admin list has %v, %v", list, err)
			}
			c.mustRun(t)
			c.expectControls(t)
			if r := c.row(t, hashN(1)); r.seedDone.Valid {
				t.Fatal("still stored as done")
			}
			// So the page's silence is not enough any more.
			c.hn.mu.Lock()
			clear(c.hn.status)
			c.hn.mu.Unlock()
			c.mustRun(t)
			c.expectControls(t)
		})
	}
}

func TestOnePageReadPerRun(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: 40 * time.Hour})
	c.add(t, tor{n: 2, viewed: 40 * time.Hour, seedDone: time.Hour})
	c.add(t, tor{n: 3, video: "tt2:1:1", viewed: time.Hour})
	c.add(t, tor{n: 4, viewed: time.Hour})
	for n := 1; n <= 4; n++ {
		c.done(n)
	}
	c.mustRun(t)
	c.expectControls(t, delCtl(1), delCtl(2), stopCtl(3))
	if n, _ := c.hn.calls(); n != 1 {
		t.Fatalf("page reads = %d, want 1", n)
	}
}

// --- nCore ids ---------------------------------------------------------------

func TestFailedHashLookupIsTriedOncePerRun(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, noNcore: true})
	c.done(1)
	c.done(2) // a torrent that nCore no longer has
	c.hn.hashes[ncoreN(1)] = hashN(1)
	c.hn.hashErr[ncoreN(1)] = errors.New("timeout")
	c.hn.hashErr[ncoreN(2)] = &ncore.TorrentNotFoundError{ID: ncoreN(2)}
	c.mustRun(t)
	if _, calls := c.hn.calls(); !slices.Equal(calls, []string{ncoreN(2), ncoreN(1)}) {
		t.Fatalf("calls = %v", calls)
	}
	c.mustRun(t)
	if _, calls := c.hn.calls(); !slices.Equal(calls, []string{ncoreN(2), ncoreN(1), ncoreN(1)}) {
		t.Fatalf("calls = %v; only the failed one is worth another try", calls)
	}
	c.expectControls(t)
	c.hn.mu.Lock()
	delete(c.hn.hashErr, ncoreN(1))
	c.hn.mu.Unlock()
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
}

// --- views -------------------------------------------------------------------

// Deleting a user deletes their views.
func TestDeletedUsersPlayStillCounts(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, viewed: time.Hour, seedDone: time.Hour})
	if err := c.store.SetLastVideo(context.Background(), hashN(1), "tt1"); err != nil {
		t.Fatal(err)
	}
	c.mustExec(t, `DELETE FROM users WHERE id = (SELECT id FROM users ORDER BY id LIMIT 1)`)
	c.clk.advance(12*time.Hour - time.Second)
	c.mustRun(t)
	c.expectControls(t)
	if list, err := c.store.Stats(context.Background()); err != nil || len(list) != 1 || list[0].LastPlayedAt != epoch.UnixMilli() {
		t.Fatalf("stats = %+v, %v", list, err)
	}
	c.clk.advance(time.Second)
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
}

// The page can list every torrent the account ever downloaded, so a row without
// an nCore id must not have the cleanup fetch them all at once.
func TestHashLookupsAreBoundedPerRun(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, noNcore: true})
	c.done(1)
	c.hn.hashes[ncoreN(1)] = hashN(1)
	for i := range maxLookups + 5 {
		id := fmt.Sprint(5_000_000 + i) // newer than the torrent
		c.hn.status[id] = false
		c.hn.hashes[id] = "someone else's"
	}
	c.mustRun(t)
	_, calls := c.hn.calls()
	if len(calls) != maxLookups || calls[0] != fmt.Sprint(5_000_000+maxLookups+4) {
		t.Fatalf("%d lookups in the first run, starting with %v; want %d, the newest first", len(calls), calls[:1], maxLookups)
	}
	c.expectControls(t)
	c.mustRun(t)
	if _, calls := c.hn.calls(); len(calls) != maxLookups+6 {
		t.Fatalf("%d lookups after two runs, want %d", len(calls), maxLookups+6)
	}
	c.expectControls(t, delCtl(1))
}

// Ids that fail every time must not use up the lookups of every run.
func TestFailingLookupsDoNotStarveTheOthers(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, noNcore: true})
	c.done(1)
	c.hn.hashes[ncoreN(1)] = hashN(1)
	for i := range maxLookups {
		id := fmt.Sprint(5_000_000 + i)
		c.hn.status[id] = false
		c.hn.hashErr[id] = errors.New("no download link")
	}
	c.mustRun(t)
	c.expectControls(t)
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
}

// --- a queued torrent that vanished ------------------------------------------

// vanish adds the row of a queued torrent whose entry somebody then removed.
func (c cenv) vanish(t *testing.T, s tor) {
	t.Helper()
	s.queued = true
	c.add(t, s)
	c.tb.set(func(f *fakeTorbox) { f.queue = nil })
}

func (c cenv) expectRow(t *testing.T, n int, want bool) {
	t.Helper()
	if got := c.rowExists(t, n); got != want {
		t.Fatalf("row exists: %v, want %v", got, want)
	}
}

// Removed from the queue by hand, and added again by hand later: the new copy
// is not the addon's.
func TestHandAddedCopyAfterARemovedQueueEntryIsKept(t *testing.T) {
	for name, oldRow := range map[string]bool{"new row": false, "row from before the migration": true} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.vanish(t, tor{n: 1, noNcore: true, video: "-", oldRow: oldRow})
			c.mustRun(t)
			c.clk.advance(time.Hour)
			c.mustRun(t)
			c.expectRow(t, 1, false)
			c.tb.put(apiTorrent{ID: 555, Hash: hashN(1), Name: "By hand", DownloadFinished: true, Active: true, DownloadState: "uploading",
				CreatedAt: c.clk.Now().Format(time.RFC3339)})
			c.done(1)
			c.hn.hashes[ncoreN(1)] = hashN(1)
			for _, wait := range []time.Duration{0, 25 * time.Hour, 15 * 24 * time.Hour} {
				c.clk.advance(wait)
				c.mustRun(t)
			}
			c.expectControls(t)
		})
	}
}

func TestVanishedRowIsDroppedAfterTwoRunsAnHourApart(t *testing.T) {
	c := newCleanupEnv(t)
	c.vanish(t, tor{n: 1})
	c.mustRun(t)
	c.clk.advance(time.Hour - time.Second)
	c.mustRun(t)
	c.expectRow(t, 1, true)
	c.clk.advance(time.Second)
	if _, err := c.store.Unnecessary(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.expectRow(t, 1, true) // a list drops nothing
	c.mustRun(t)
	c.expectRow(t, 1, false)
}

// A row with an id is about one copy: it is no danger, and stays.
func TestGoneTorrentWithAnIDKeepsItsRow(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1})
	c.tb.set(func(f *fakeTorbox) { clear(f.torrents) })
	for range 3 {
		c.mustRun(t)
		c.clk.advance(2 * time.Hour)
	}
	c.expectRow(t, 1, true)
}

func TestVanishedRowStaysWhen(t *testing.T) {
	entry := apiQueued{ID: 901, Hash: hashN(1), Name: "Torrent.1"}
	for name, between := range map[string]func(t *testing.T, c cenv){
		"a run saw it queued": func(t *testing.T, c cenv) {
			c.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{entry} })
			c.mustRun(t)
			c.tb.set(func(f *fakeTorbox) { f.queue = nil })
		},
		"the admin list saw it queued": func(t *testing.T, c cenv) {
			c.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{entry} })
			if _, err := c.store.Stats(context.Background()); err != nil {
				t.Fatal(err)
			}
			c.tb.set(func(f *fakeTorbox) { f.queue = nil })
		},
		"the admin list saw it started": func(t *testing.T, c cenv) {
			c.tb.put(apiTorrent{ID: 101, Hash: hashN(1), Name: "Torrent.1"})
			if _, err := c.store.Stats(context.Background()); err != nil {
				t.Fatal(err)
			}
			c.tb.set(func(f *fakeTorbox) { clear(f.torrents) })
		},
		"a play saw it queued": func(t *testing.T, c cenv) {
			c.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{entry} })
			if _, err := c.store.Ensure(context.Background(), hashN(1), sourceID, false); err != nil {
				t.Fatal(err)
			}
			c.tb.set(func(f *fakeTorbox) { f.queue = nil })
		},
		"it was requested": func(t *testing.T, c cenv) { c.view(t, 1, 0) },
		"it was played": func(t *testing.T, c cenv) {
			if err := c.store.SetLastVideo(context.Background(), hashN(1), "tt1"); err != nil {
				t.Fatal(err)
			}
		},
		"it was added again": func(t *testing.T, c cenv) {
			if err := c.store.claim(context.Background(), hashN(1), ncoreN(1)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.vanish(t, tor{n: 1, added: time.Hour})
			c.mustRun(t)
			c.clk.advance(30 * time.Minute)
			between(t, c)
			c.clk.advance(30 * time.Minute)
			c.mustRun(t)
			c.expectRow(t, 1, true)
			// The hour starts again.
			c.clk.advance(time.Hour)
			c.mustRun(t)
			c.expectRow(t, 1, false)
		})
	}
}

// Missing counts only when both lists were read.
func TestVanishedRowNeedsBothLists(t *testing.T) {
	for name, set := range map[string]func(f *fakeTorbox, code string){
		"mylist": func(f *fakeTorbox, code string) { f.listErr = code },
		"queue":  func(f *fakeTorbox, code string) { f.queueErr = code },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.vanish(t, tor{n: 1})
			for range 3 {
				c.tb.set(func(f *fakeTorbox) { set(f, "RATE_LIMIT_EXCEEDED") })
				if _, _, err := c.run(t); err == nil {
					t.Fatal("want an error")
				}
				c.clk.advance(2 * time.Hour)
			}
			c.tb.set(func(f *fakeTorbox) { set(f, "") })
			c.mustRun(t)
			c.expectRow(t, 1, true)
		})
	}
}

// Requested, or uploaded again, between the lists and the end of the run.
func TestVanishedRowStaysWhenItIsWantedDuringTheRun(t *testing.T) {
	for name, during := range map[string]func(c cenv){
		"requested":   func(c cenv) { c.view(t, 1, 0) },
		"added again": func(c cenv) { _ = c.store.claim(context.Background(), hashN(1), ncoreN(1)) },
		"seen queued": func(c cenv) {
			c.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{{ID: 901, Hash: hashN(1)}} })
			_, _ = c.store.Ensure(context.Background(), hashN(1), sourceID, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.vanish(t, tor{n: 1})
			c.add(t, tor{n: 2, viewed: time.Hour}) // makes the run read nCore's page
			c.mustRun(t)
			c.clk.advance(time.Hour)
			c.hn.afterStatus = func() { during(c) }
			c.mustRun(t)
			c.expectRow(t, 1, true)
		})
	}
}

// The second run finds somebody else's copy instead: the row says so from now
// on, it is not dropped.
func TestVanishedOldRowIsKeptForSomebodyElsesCopy(t *testing.T) {
	c := newCleanupEnv(t)
	c.vanish(t, tor{n: 1, oldRow: true})
	c.mustRun(t)
	c.clk.advance(time.Hour)
	c.tb.put(apiTorrent{ID: 555, Hash: hashN(1), Name: "By hand", Active: true}) // no created_at
	c.mustRun(t)
	if r := c.row(t, hashN(1)); !r.found || r.added != int64(foreign) {
		t.Fatalf("row = %+v, want a foreign one", r)
	}
	c.expectControls(t)
}

// A refused upload can put an old, undecided row back during a run.
func TestStepNeedsASettledOwner(t *testing.T) {
	for _, o := range []owner{unsettled, foreign, ours} {
		c := newCleanupEnv(t)
		c.add(t, tor{n: 1, viewed: 13 * time.Hour})
		c.done(1)
		c.store.beforeStep = func(string) { c.mustExec(t, `UPDATE torbox_torrents SET added_by_addon = ?`, o) }
		c.mustRun(t)
		if o == ours {
			c.expectControls(t, delCtl(1))
		} else {
			c.expectControls(t)
		}
	}
}
