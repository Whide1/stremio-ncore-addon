package torboxstore

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
)

const (
	day      = 24 * 60 * 60 // an eta
	startCtl = "queue-start:902"
)

func resumeCtl(n int) string { return fmt.Sprintf("resume:%d", 100+n) }

// spendPause makes the click on torrent n one that a torrent was paused for
// already, so no other is. (The paused one is gone from TorBox.)
func (c cenv) spendPause(t *testing.T, n int) {
	t.Helper()
	c.insertRow(t, hashN(900+n), int64(1900+n), c.clk.Now().UnixMilli(), 1)
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = ?, seed_paused_for = ?, seed_paused_id = torbox_id WHERE info_hash = ?`,
		c.clk.Now().UnixMilli(), hashN(n), hashN(900+n))
}

// expectPaused checks which of the torrents 1 to 9 are stored as paused.
func (c cenv) expectPaused(t *testing.T, want ...int) {
	t.Helper()
	var got []int
	for n := 1; n < 10; n++ {
		r := c.row(t, hashN(n))
		if r.pausedAt.Valid != r.pausedFor.Valid || r.pausedAt.Valid != r.pausedID.Valid {
			t.Fatalf("half a pause: %+v", r)
		}
		if r.pausedAt.Valid {
			got = append(got, n)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("paused = %v, want %v", got, want)
	}
}

// change edits the torrents on TorBox that have the info hash of torrent n.
func (c cenv) change(n int, fn func(tr *apiTorrent)) {
	c.tb.set(func(f *fakeTorbox) {
		for id, tr := range f.torrents {
			if strings.EqualFold(tr.Hash, hashN(n)) {
				fn(&tr)
				f.torrents[id] = tr
			}
		}
	})
}

func (c cenv) finish(n int) { c.change(n, func(tr *apiTorrent) { tr.DownloadFinished = true }) }
func (c cenv) stop(n int)   { c.change(n, func(tr *apiTorrent) { tr.Active = false }) }

func (c cenv) remove(n int) {
	c.tb.set(func(f *fakeTorbox) {
		for id, tr := range f.torrents {
			if strings.EqualFold(tr.Hash, hashN(n)) {
				delete(f.torrents, id)
			}
		}
	})
}

func count(list []string, want string) (n int) {
	for _, s := range list {
		if s == want {
			n++
		}
	}
	return n
}

func (c cenv) requests() int {
	c.tb.mu.Lock()
	defer c.tb.mu.Unlock()
	return c.tb.requests
}

// look is one run of the two minute job, two minutes later.
func (c cenv) look(cl *Cleanup) {
	c.clk.advance(resumeInterval)
	cl.resumeJob(context.Background())
}

// swapped is an account with one slot, where torrent 1 was paused for torrent
// 2, which is downloading. The pause is old enough to trust TorBox's list.
func swapped(t *testing.T) (cenv, *Cleanup) {
	t.Helper()
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: 10 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.owes(1)
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectControls(t, startCtl, stopCtl(1), startCtl)
	c.expectPaused(t, 1)
	c.tb.set(func(f *fakeTorbox) { f.controls = nil })
	c.clk.advance(clickGrace)
	return c, cl
}

// --- which torrent is paused -------------------------------------------------

func TestMostSeedingTimeLeftIsPaused(t *testing.T) {
	for name, tc := range map[string]struct {
		torrents []tor
		want     int // 0: none
	}{
		"most time left":         {[]tor{{n: 1, eta: 5 * day}, {n: 3, eta: 9 * day}, {n: 4, eta: 7 * day}}, 3},
		"unknown is the least":   {[]tor{{n: 1, added: time.Hour}, {n: 3, eta: 60}}, 3},
		"odd is unknown":         {[]tor{{n: 1, eta: "9999999", added: time.Hour}, {n: 3, eta: -5, added: time.Hour}, {n: 4, eta: 60}}, 4},
		"all unknown: newest":    {[]tor{{n: 1}, {n: 3, added: 30 * time.Hour}, {n: 4, added: 90 * time.Hour}}, 3},
		"equal: newest":          {[]tor{{n: 1, eta: day}, {n: 3, eta: day, added: 30 * time.Hour}}, 3},
		"foreign":                {[]tor{{n: 1, eta: 9 * day, foreign: true}, {n: 3, eta: 60}}, 3},
		"only foreign":           {[]tor{{n: 1, eta: 9 * day, foreign: true}}, 0},
		"unsettled, foreign":     {[]tor{{n: 1, eta: 9 * day, oldRow: true, createdAt: "2020-01-01T00:00:00Z"}}, 0},
		"unsettled, the addon's": {[]tor{{n: 1, eta: 9 * day, oldRow: true, createdAt: epoch.Add(-48 * time.Hour).Format(time.RFC3339)}}, 1},
		"still downloading":      {[]tor{{n: 1, eta: 9 * day, running: true}}, 0},
		"not active":             {[]tor{{n: 1, eta: 9 * day, passive: true}, {n: 3, running: true}}, 0},
		"id not stored yet":      {[]tor{{n: 1, eta: 9 * day, noID: true}}, 0},
		"none":                   {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			// Without the cleanup, which would take the id of a started torrent.
			c.mustExec(t, `UPDATE configuration SET delete_after_hitnrun = 0`)
			c.add(t, tor{n: 2, queued: true, added: time.Minute})
			slots := 0
			for _, s := range tc.torrents {
				c.add(t, s)
				if !s.passive {
					slots++
				}
			}
			c.setSlots(slots)
			c.click(c.cleanup(), 2)
			if tc.want == 0 {
				c.expectControls(t, startCtl)
				c.expectPaused(t)
				return
			}
			c.expectControls(t, startCtl, stopCtl(tc.want), startCtl)
			c.expectPaused(t, tc.want)
			r := c.row(t, hashN(tc.want))
			if r.pausedAt.Int64 != epoch.UnixMilli() || r.pausedFor.String != hashN(2) {
				t.Fatalf("row = %+v", r)
			}
			if c.queueLen() != 0 {
				t.Fatal("still queued")
			}
			if n, hashes := c.hn.calls(); n > 1 || len(hashes) != 0 {
				t.Fatalf("nCore was asked: %d, %v", n, hashes)
			}
		})
	}
}

// A torrent that needs no more seeding goes before all that owe it, whatever
// their seeding time left, also with the cleanup off.
func TestATorrentPastItsHitnrunIsPausedFirst(t *testing.T) {
	const owes, done = true, false
	for name, tc := range map[string]struct {
		torrents []tor
		page     map[int]bool // nil: it cannot be read
		want     int
		pages    int
		stored   []int // done according to the rows afterwards
	}{
		"done on the page":        {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day}}, map[int]bool{1: owes, 3: done}, 3, 1, []int{3}},
		"two done: most time":     {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day}, {n: 4, eta: 2 * day}}, map[int]bool{1: owes, 3: done, 4: done}, 4, 1, []int{3, 4}},
		"none done: most time":    {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day}}, map[int]bool{1: owes, 3: owes}, 1, 1, nil},
		"stored, not listed":      {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day, seedDone: time.Hour}}, map[int]bool{1: owes}, 3, 1, []int{3}},
		"stored, owes after all":  {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day, seedDone: time.Hour}}, map[int]bool{1: owes, 3: owes}, 1, 1, nil},
		"page fails, stored":      {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day, seedDone: time.Hour}}, nil, 3, 1, []int{3}},
		"page fails, not stored":  {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day}}, nil, 1, 1, nil},
		"too young to be done":    {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day, added: 23 * time.Hour}}, map[int]bool{1: owes, 3: done}, 1, 1, nil},
		"nCore id not known":      {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day, noNcore: true}}, map[int]bool{1: owes, 3: done}, 1, 1, nil},
		"somebody else's is done": {[]tor{{n: 1, eta: 9 * day}, {n: 3, eta: day, foreign: true}}, map[int]bool{1: owes, 3: done}, 1, 0, nil},
		"no choice":               {[]tor{{n: 1, eta: 9 * day}}, map[int]bool{1: owes}, 1, 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.mustExec(t, `UPDATE configuration SET delete_after_hitnrun = 0`)
			c.add(t, tor{n: 2, queued: true, added: time.Minute})
			for _, s := range tc.torrents {
				c.add(t, s)
			}
			c.hn.status = map[string]bool{}
			for n, o := range tc.page {
				c.hn.status[ncoreN(n)] = o
			}
			if tc.page == nil {
				c.hn.statusErr = errors.New("nCore is down")
			}
			c.setSlots(len(tc.torrents))
			c.click(c.cleanup(), 2)
			c.expectControls(t, startCtl, stopCtl(tc.want), startCtl)
			c.expectPaused(t, tc.want)
			if n, hashes := c.hn.calls(); n != tc.pages || len(hashes) != 0 {
				t.Fatalf("nCore calls = %d, %v", n, hashes)
			}
			var stored []int
			for n := 1; n < 10; n++ {
				if c.row(t, hashN(n)).seedDone.Valid {
					stored = append(stored, n)
				}
			}
			if !slices.Equal(stored, tc.stored) {
				t.Fatalf("stored as done = %v, want %v", stored, tc.stored)
			}
		})
	}
}

// The row's torrent is gone; what is on the account is somebody else's copy.
func TestAnotherCopyIsNeverPaused(t *testing.T) {
	c := newCleanupEnv(t)
	c.mustExec(t, `UPDATE configuration SET delete_after_hitnrun = 0`)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.mustExec(t, `UPDATE torbox_torrents SET torbox_id = 555 WHERE info_hash = ?`, hashN(1))
	c.click(c.cleanup(), 2)
	c.expectControls(t, startCtl)
	c.expectPaused(t)
}

// Somebody waits for torrent 1 as well: it is no way to make room.
func TestAWantedTorrentIsNotPaused(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	cl := c.cleanup()
	cl.OnQueued(hashN(1), c.clk.Now())
	c.click(cl, 2)
	c.expectControls(t, startCtl)
	c.expectPaused(t)
}

func TestNothingIsPausedWhenTheCleanupFreedASlot(t *testing.T) {
	for name, late := range map[string]int{"at once": 0, "released late": 2} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.setSlots(2)
			c.add(t, tor{n: 1, viewed: 40 * time.Hour})
			c.add(t, tor{n: 3, eta: day, viewed: time.Minute})
			c.add(t, tor{n: 2, queued: true, added: time.Minute})
			c.done(1)
			c.tb.set(func(f *fakeTorbox) { f.lateSlots = late })
			c.click(c.cleanup(), 2)
			want := []string{delCtl(1), startCtl}
			for range late {
				want = append(want, startCtl)
			}
			c.expectControls(t, want...)
			c.expectPaused(t)
		})
	}
}

func TestAFreeSlotPausesNothing(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.click(c.cleanup(), 2)
	c.expectControls(t, startCtl)
	c.expectPaused(t)
}

// Full slots are the only reason to stop a torrent.
func TestAnotherRefusalPausesNothing(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"queue-start": "MONTHLY_LIMIT"} })
	c.click(c.cleanup(), 2)
	c.expectControls(t, startCtl)
	c.expectPaused(t)
}

// --- one pause per click -----------------------------------------------------

func TestOneClickPausesOneTorrent(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 2 * day})
	c.add(t, tor{n: 3, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	cl := c.cleanup()
	c.click(cl, 2)
	want := []string{startCtl, stopCtl(1), startCtl, startCtl, startCtl}
	c.expectControls(t, want...)
	// The player asks on and on; the hourly run comes by.
	for range 3 {
		c.clk.advance(time.Hour)
		c.click(cl, 2)
	}
	if got := c.tb.controlsDone(); slices.Contains(got, stopCtl(3)) {
		t.Fatalf("a second torrent was stopped: %q", got)
	}
	c.expectPaused(t, 1)
}

func TestTwoClicksPauseTwoTorrents(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(3)
	c.add(t, tor{n: 1, eta: 2 * day})
	c.add(t, tor{n: 4, eta: 3 * day})
	c.add(t, tor{n: 5, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	cl := c.cleanup()
	cl.OnQueued(hashN(2), c.clk.Now())
	c.clk.advance(time.Second)
	c.click(cl, 3)
	c.expectControls(t, "queue-start:903", // the newest click first
		stopCtl(4), "queue-start:903", startCtl,
		stopCtl(1), startCtl)
	c.expectPaused(t, 1, 4)
	if a, b := c.row(t, hashN(4)).pausedFor.String, c.row(t, hashN(1)).pausedFor.String; a != hashN(3) || b != hashN(2) {
		t.Fatalf("paused for %s and %s", a, b)
	}
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

// Slots that do not come free are no reason to stop more torrents.
func TestNoSecondPauseWhileTheFirstSlotIsNotFree(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 2 * day})
	c.add(t, tor{n: 4, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	cl := c.cleanup()
	cl.OnQueued(hashN(2), c.clk.Now())
	c.clk.advance(time.Second)
	c.click(cl, 3)
	c.expectPaused(t, 1)
}

// Paused seconds ago for one click, the torrent may still be listed as active.
func TestAJustPausedTorrentIsNotPausedForAnotherClick(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectPaused(t, 1)
	c.change(1, func(tr *apiTorrent) { tr.Active = true }) // the list lags
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.clk.advance(time.Second)
	c.click(cl, 3)
	c.expectControls(t, startCtl, stopCtl(1), startCtl, "queue-start:903")
	if r := c.row(t, hashN(1)); r.pausedFor.String != hashN(2) {
		t.Fatalf("row = %+v", r)
	}
}

// Resumed and clearly active again, it can make room once more. While it is
// still stored as paused, another torrent goes.
func TestAResumedTorrentCanBePausedAgain(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.setSlots(2)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
	c.change(2, func(tr *apiTorrent) { tr.ID, tr.Hash = 900, "someone's" }) // no candidate
	c.look(cl)
	c.look(cl)
	c.expectPaused(t)
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.click(cl, 3)
	c.expectControls(t, resumeCtl(1), "queue-start:903", stopCtl(1), "queue-start:903")
	if r := c.row(t, hashN(1)); r.pausedFor.String != hashN(3) || r.pausedAt.Int64 != c.clk.Now().UnixMilli() {
		t.Fatalf("row = %+v", r)
	}
	// It is a new pause: the resume of the last one does not hold it up.
	c.finish(3)
	c.setSlots(3)
	c.clk.advance(clickGrace)
	c.look(cl)
	if got := c.tb.controlsDone(); got[len(got)-1] != resumeCtl(1) {
		t.Fatalf("not resumed: %q", got)
	}
}

// --- the stop ----------------------------------------------------------------

func TestThePauseIsStoredBeforeTheStop(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	var atStop row
	c.tb.set(func(f *fakeTorbox) {
		f.beforeControl = func(op string) {
			if op == "stop_seeding" {
				atStop = c.row(t, hashN(1))
			}
		}
	})
	c.click(c.cleanup(), 2)
	if !atStop.pausedAt.Valid || atStop.pausedFor.String != hashN(2) {
		t.Fatalf("row when TorBox got the stop = %+v", atStop)
	}
}

func TestNothingIsStoppedWhenThePauseCannotBeStored(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.mustExec(t, `CREATE TRIGGER no_pause BEFORE UPDATE OF seed_paused_at ON torbox_torrents BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	c.click(c.cleanup(), 2)
	c.expectControls(t, startCtl)
}

// A play uploaded the torrent again after its row was read.
func TestAChangedRowIsNotPaused(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, eta: day})
	rows, err := c.store.loadRows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := rows[0]
	for _, change := range []string{`created_at = created_at + 1`, `torbox_id = 7`, `added_by_addon = 0`, `seed_paused_at = 1, seed_paused_for = 'x'`} {
		c.mustExec(t, `DELETE FROM torbox_torrents`)
		c.insertRow(t, r.hash, r.torboxID, r.created, 1)
		c.mustExec(t, `UPDATE torbox_torrents SET `+change)
		want := c.row(t, r.hash)
		p := pause{at: sql.NullInt64{Int64: 5, Valid: true}}
		if err := c.store.setPause(context.Background(), r, p); err == nil {
			t.Errorf("%s: no error", change)
		}
		if got := c.row(t, r.hash); got != want {
			t.Errorf("%s: row = %+v, want %+v", change, got, want)
		}
	}
	// Handed over since it was read.
	c.mustExec(t, `DELETE FROM torbox_torrents`)
	c.insertRow(t, r.hash, r.torboxID, r.created, 1)
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = 1, seed_paused_for = 'y', seed_paused_id = 101`)
	r.pause = pause{at: sql.NullInt64{Int64: 1, Valid: true}, madeFor: sql.NullString{String: "x", Valid: true}}
	if err := c.store.setPause(context.Background(), r, pause{}); err == nil || !c.row(t, r.hash).pausedAt.Valid {
		t.Errorf("a pause for another download was ended: %v", err)
	}
}

func TestARefusedStopUndoesThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"stop_seeding": "INVALID_OPERATION"} })
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectControls(t, startCtl, stopCtl(1))
	c.expectPaused(t)
	// The next run may try again.
	c.tb.set(func(f *fakeTorbox) { f.controlErr = nil })
	c.clk.advance(time.Minute)
	c.click(cl, 2)
	c.expectPaused(t, 1)
}

// Without TorBox's own answer the torrent may be stopped, so the pause stays,
// and the torrent is resumed in the end.
func TestALostStopAnswerKeepsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lostAnswer = map[string]bool{"stop_seeding": true} })
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectControls(t, startCtl, stopCtl(1), startCtl) // the slot is there
	c.expectPaused(t, 1)
	c.remove(2)
	c.clk.advance(clickGrace)
	c.look(cl)
	c.look(cl)
	c.look(cl)
	c.expectControls(t, startCtl, stopCtl(1), startCtl, resumeCtl(1))
	c.expectPaused(t)
}

// The stop never reached TorBox: the torrent goes on seeding, and the pause is
// over once the list can be trusted.
func TestAStopThatNeverHappenedEndsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) {
		f.lostAnswer = map[string]bool{"stop_seeding": true}
		f.afterControl = func() { c.change(1, func(tr *apiTorrent) { tr.Active = true }) }
	})
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectPaused(t, 1)
	for range 29 { // 58 minutes: the stop may still show
		c.look(cl)
	}
	c.expectPaused(t, 1)
	c.look(cl)
	c.expectPaused(t)
	if slices.Contains(c.tb.controlsDone(), resumeCtl(1)) {
		t.Fatal("resumed an active torrent")
	}
}

// TorBox can take longer than minutes to show a stop. Until then the torrent is
// listed as active, and the pause must outlive that: it would never be resumed,
// and a second torrent would be stopped for the same click.
func TestAStopThatShowsLateKeepsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 4, eta: 8 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) {
		f.afterControl = func() { c.change(1, func(tr *apiTorrent) { tr.Active = true }) }
	})
	cl := c.cleanup()
	c.click(cl, 2)
	for range 10 { // 20 minutes, in which the player asks again
		c.look(cl)
		c.click(cl, 2)
	}
	if slices.Contains(c.tb.controlsDone(), stopCtl(4)) {
		t.Fatal("a second torrent was stopped for one click")
	}
	c.expectPaused(t, 1)
	// The admin list says what TorBox says.
	if got, err := c.store.Stats(context.Background()); err != nil || slices.ContainsFunc(got, func(s torrentstore.Summary) bool { return s.State == "paused" }) {
		t.Fatalf("stats = %+v, %v", got, err)
	}
	// Another click must not take it for a seeding torrent either.
	c.tb.set(func(f *fakeTorbox) { f.afterControl = nil })
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.click(cl, 3)
	if n := count(c.tb.controlsDone(), stopCtl(1)); n != 1 {
		t.Fatalf("torrent 1 was stopped %d times", n)
	}
	c.stop(1) // now the stop shows
	c.setSlots(9)
	c.look(cl)
	c.finish(2)
	c.finish(3)
	for range 4 {
		c.look(cl)
	}
	if !slices.Contains(c.tb.controlsDone(), resumeCtl(1)) {
		t.Fatalf("not resumed: %q", c.tb.controlsDone())
	}
	c.expectPaused(t)
}

// Also when TorBox was not asked to resume it since the addon started.
func TestAStaleListDoesNotEndAPause(t *testing.T) {
	c, cl := swapped(t)
	c.clk.advance(2 * slotGrace)
	c.change(1, func(tr *apiTorrent) { tr.Active = true })
	c.look(cl)
	c.expectPaused(t, 1)
	c.stop(1)
	c.look(cl)
	c.change(1, func(tr *apiTorrent) { tr.Active = true }) // once more
	c.look(cl)
	c.expectPaused(t, 1)
	c.stop(1)
	c.finish(2)
	c.setSlots(2)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
}

// Two looks right after each other prove no more than one.
func TestAPauseNeedsTwoLooksApart(t *testing.T) {
	c, cl := swapped(t)
	c.clk.advance(2 * slotGrace)
	c.change(1, func(tr *apiTorrent) { tr.Active = true })
	c.look(cl)
	c.clk.advance(resumeInterval - time.Second)
	cl.resumeJob(context.Background())
	c.expectPaused(t, 1)
	c.clk.advance(time.Second)
	cl.resumeJob(context.Background())
	c.expectPaused(t)
}

// --- a refused candidate -----------------------------------------------------

func TestARefusedCandidateIsFollowedByTheNext(t *testing.T) {
	for name, tc := range map[string]struct {
		code          string
		next, unclear bool
	}{
		"about the torrent": {"INVALID_OPERATION", true, false},
		"gone":              {"ITEM_NOT_FOUND", true, false},
		"rate limit":        {"RATE_LIMIT_EXCEEDED", false, false},
		"key":               {"BAD_TOKEN", false, false},
		// It may have stopped all the same.
		"no clear reason": {"UNKNOWN_ERROR", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.setSlots(3)
			c.add(t, tor{n: 1, eta: 9 * day})
			c.add(t, tor{n: 3, eta: 8 * day})
			c.add(t, tor{n: 4, eta: 7 * day})
			c.add(t, tor{n: 2, queued: true, added: time.Minute})
			c.tb.set(func(f *fakeTorbox) {
				f.beforeControl = func(string) {
					c.tb.set(func(f *fakeTorbox) {
						f.controlErr = nil
						if !slices.Contains(f.controls, stopCtl(1)) {
							f.controlErr = map[string]string{"stop_seeding": tc.code}
						}
					})
				}
			})
			c.click(c.cleanup(), 2)
			if tc.unclear {
				c.expectControls(t, startCtl, stopCtl(1), startCtl, startCtl, startCtl)
				c.expectPaused(t, 1)
				return
			}
			if !tc.next {
				c.expectControls(t, startCtl, stopCtl(1))
				c.expectPaused(t)
				return
			}
			c.expectControls(t, startCtl, stopCtl(1), stopCtl(3), startCtl)
			c.expectPaused(t, 3)
		})
	}
}

// Refused, and the pause cannot be undone: it counts for the click.
func TestNoSecondStopWhenTheUndoFails(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 3, eta: 8 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"stop_seeding": "INVALID_OPERATION"} })
	c.mustExec(t, `CREATE TRIGGER no_undo BEFORE UPDATE OF seed_paused_at ON torbox_torrents WHEN NEW.seed_paused_at IS NULL BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	c.click(c.cleanup(), 2)
	c.expectControls(t, startCtl, stopCtl(1))
	c.expectPaused(t, 1)
}

// --- another click gets the slot ---------------------------------------------

// A click that comes in while a torrent is stopped for an older one goes first.
func TestAClickDuringTheStopGetsTheSlotAndThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 4, eta: 8 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	cl := c.cleanup()
	c.tb.set(func(f *fakeTorbox) {
		f.beforeControl = func(op string) {
			if op == "stop_seeding" {
				cl.OnQueued(hashN(3), c.clk.Now().Add(time.Second))
			}
		}
	})
	c.click(cl, 2)
	c.expectControls(t, startCtl, stopCtl(1), "queue-start:903", startCtl, stopCtl(4), startCtl)
	c.expectPaused(t, 1, 4)
	if a, b := c.row(t, hashN(1)).pausedFor.String, c.row(t, hashN(4)).pausedFor.String; a != hashN(3) || b != hashN(2) {
		t.Fatalf("paused for %s and %s", a, b)
	}
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

// The slot comes free late, and goes to a newer click in the job of that click
// or in the two minute job.
func TestALateSlotTakenByAnotherClickTakesThePauseAlong(t *testing.T) {
	for name, job := range map[string]func(c cenv, cl *Cleanup){
		"its own job":        func(c cenv, cl *Cleanup) { c.click(cl, 3) },
		"the two minute job": func(c cenv, cl *Cleanup) { cl.OnQueued(hashN(3), c.clk.Now()); c.look(cl) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.setSlots(2)
			c.add(t, tor{n: 1, eta: 9 * day})
			c.add(t, tor{n: 4, eta: 8 * day})
			c.add(t, tor{n: 2, queued: true, added: time.Minute})
			cl := c.cleanup()
			c.tb.set(func(f *fakeTorbox) { f.lateSlots = 4 })
			c.click(cl, 2)
			c.add(t, tor{n: 3, queued: true, added: time.Second})
			c.clk.advance(time.Minute)
			job(c, cl)
			if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(3) {
				t.Fatalf("1 is paused for %s", got)
			}
			c.clk.advance(time.Minute)
			c.click(cl, 2)
			if c.queueLen() != 0 {
				t.Fatalf("2 was never started: %q", c.tb.controlsDone())
			}
			c.expectPaused(t, 1, 4)
		})
	}
}

// The answer to the start is lost, or TorBox starts the entry itself: its queue
// and list tell who got the slot.
func TestASlotTakenUnseenTakesThePauseAlong(t *testing.T) {
	for name, tc := range map[string]struct{ listed, active bool }{
		"started":                {true, true},
		"listed without a slot":  {true, false},
		"removed from the queue": {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.setSlots(2)
			c.add(t, tor{n: 1, eta: 9 * day})
			c.add(t, tor{n: 4, eta: 8 * day, foreign: true})
			c.add(t, tor{n: 2, queued: true, added: time.Minute})
			c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
			cl := c.cleanup()
			c.click(cl, 2)
			cl.OnQueued(hashN(3), c.clk.Now())
			if tc.listed {
				c.tb.put(apiTorrent{ID: 60, Hash: hashN(3), Active: tc.active})
			}
			c.clk.advance(time.Minute)
			c.click(cl, 2)
			want := hashN(2)
			if tc.active {
				want = hashN(3)
			}
			if got := c.row(t, hashN(1)).pausedFor.String; got != want {
				t.Fatalf("1 is paused for %s, want %s", got, want)
			}
		})
	}
}

// The player asks for the started download, which gives its row a new time, while
// the click is still remembered. It must not take one pause after the other.
func TestAStartedDownloadTakesOnePauseOnly(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 4, eta: 8 * day})
	c.add(t, tor{n: 5, eta: 7 * day})
	c.add(t, tor{n: 6, eta: 6 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	cl := c.cleanup()
	c.click(cl, 2)
	c.tb.put(apiTorrent{ID: 60, Hash: hashN(3), Active: true})
	cl.OnQueued(hashN(3), c.clk.Now())
	for range 4 {
		c.clk.advance(time.Minute)
		c.mustExec(t, `DELETE FROM torbox_torrents WHERE info_hash = ?`, hashN(3))
		c.insertRow(t, hashN(3), 60, c.clk.Now().UnixMilli(), 1)
		c.click(cl, 2)
	}
	c.expectPaused(t, 1, 4)
}

// The player asks again while the start is sent. The download has the slot that
// was free then, so it must not take the pause of the next click.
func TestADownloadStartedInAFreeSlotTakesNoPause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(3)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 4, eta: 8 * day})
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	cl := c.cleanup()
	c.tb.set(func(f *fakeTorbox) {
		f.beforeControl = func(op string) {
			if op == "start" {
				cl.OnQueued(hashN(3), c.clk.Now().Add(time.Second))
			}
		}
	})
	c.click(cl, 3)
	c.tb.set(func(f *fakeTorbox) { f.beforeControl, f.lateSlots = nil, 1000 })
	c.add(t, tor{n: 2, queued: true, added: time.Second})
	for range 3 {
		c.clk.advance(time.Minute)
		c.click(cl, 2)
	}
	c.expectPaused(t, 1)
	if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(2) {
		t.Fatalf("1 is paused for %s", got)
	}
	// Remembered only while somebody waits for it.
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 0 })
	c.clk.advance(clickGrace)
	c.click(cl, 2)
	c.click(cl, 2)
	if len(cl.placed) != 0 {
		t.Fatalf("placed = %v", cl.placed)
	}
}

// Started once, but back in the queue and refused: it waits like any other, and
// takes the pause when it gets the slot unseen.
func TestAStartedDownloadThatWaitsAgainCountsAsWaiting(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 4, foreign: true})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	cl := c.cleanup()
	c.click(cl, 2)
	c.add(t, tor{n: 3, queued: true, added: time.Second})
	cl.placed[hashN(3)] = true
	c.clk.advance(time.Minute)
	c.click(cl, 3)
	c.tb.set(func(f *fakeTorbox) {
		f.queue = slices.DeleteFunc(f.queue, func(q apiQueued) bool { return strings.EqualFold(q.Hash, hashN(3)) })
	})
	c.tb.put(apiTorrent{ID: 60, Hash: hashN(3), Active: true})
	c.clk.advance(time.Minute)
	c.click(cl, 2)
	if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(3) {
		t.Fatalf("1 is paused for %s", got)
	}
}

// Shutdown right after the start: the download runs, so the pause is its own.
func TestAShutdownDoesNotStopTheHandOver(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 4 })
	c.click(c.cleanup(), 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.store.handOver(ctx, apiKey, []string{hashN(3)}, nil, []torbox.Queued{{Hash: hashN(2)}, {Hash: hashN(3)}})
	if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(3) {
		t.Fatalf("1 is paused for %s", got)
	}
}

// The newest click has had its pause; the older one still gets one.
func TestAClickThatHadItsPauseDoesNotHoldUpAnother(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	c.spendPause(t, 3)
	cl := c.cleanup()
	cl.OnQueued(hashN(2), c.clk.Now())
	c.clk.advance(time.Second)
	c.click(cl, 3)
	c.expectPaused(t, 1)
	if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(2) {
		t.Fatalf("1 is paused for %s", got)
	}
}

// A pause whose own download has started stays with it.
func TestAStartedDownloadKeepsItsPause(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.click(cl, 3)
	c.expectControls(t, "queue-start:903")
	if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(2) {
		t.Fatalf("1 is paused for %s", got)
	}
}

// Both are started in one run: nobody waits any more.
func TestTwoStartsAtOnceHandNothingOver(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(3)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 4, foreign: true})
	c.add(t, tor{n: 5, foreign: true})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 4 })
	cl := c.cleanup()
	c.click(cl, 2)
	c.stop(4)
	c.add(t, tor{n: 3, queued: true, added: time.Second})
	c.clk.advance(time.Minute)
	c.click(cl, 3)
	if got := c.row(t, hashN(1)).pausedFor.String; got != hashN(2) || c.queueLen() != 0 {
		t.Fatalf("1 is paused for %s, %d queued", got, c.queueLen())
	}
}

func TestAFailedHandOverKeepsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 4 })
	cl := c.cleanup()
	c.click(cl, 2)
	c.mustExec(t, `CREATE TRIGGER no_hand_over BEFORE UPDATE OF seed_paused_for ON torbox_torrents BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	c.add(t, tor{n: 3, queued: true, added: time.Second})
	c.clk.advance(time.Minute)
	c.click(cl, 3)
	if r := c.row(t, hashN(1)); r.pausedFor.String != hashN(2) || !r.pausedAt.Valid {
		t.Fatalf("row = %+v", r)
	}
}

// The film was watched and deleted, and is played again while a torrent is still
// paused for the first time.
func TestAPauseForAnEarlierCopyDoesNotCount(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.remove(2)
	c.mustExec(t, `DELETE FROM torbox_torrents WHERE info_hash = ?`, hashN(2))
	c.add(t, tor{n: 4, eta: 5 * day})
	c.add(t, tor{n: 2, queued: true, added: time.Second})
	c.click(cl, 2)
	c.expectControls(t, startCtl, stopCtl(4), startCtl)
	c.expectPaused(t, 1, 4)
}

// --- before a torrent is stopped ---------------------------------------------

// The cleanup can take minutes, in which another torrent may have ended.
func TestASlotThatCameFreeDuringTheCleanupIsUsed(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, eta: 9 * day})
	c.add(t, tor{n: 5, eta: 60, foreign: true})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.owes(1)
	cl := c.cleanup()
	cl.fullAt = 3 // so that it is tried before the cleanup as well
	c.hn.afterStatus = func() { c.stop(5) }
	c.click(cl, 2)
	c.expectControls(t, startCtl, startCtl)
	c.expectPaused(t)
}

// --- a slot that comes free late ---------------------------------------------

func TestASlotReleasedSecondsLater(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) {
		f.beforeControl = func(op string) {
			if op == "stop_seeding" {
				c.tb.set(func(f *fakeTorbox) { f.lateSlots = 2 })
			}
		}
	})
	c.click(c.cleanup(), 2)
	c.expectControls(t, startCtl, stopCtl(1), startCtl, startCtl, startCtl)
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

// The two minute job starts the click, not the hourly one, and goes on trying:
// a refusal while the slot is due says nothing about the number of slots.
func TestASlotReleasedMinutesLater(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 7 })
	cl := c.cleanup()
	c.click(cl, 2) // four refusals: before the pause and after it
	c.clk.advance(time.Minute)
	c.click(cl, 2) // the player asks again: the fifth and sixth
	c.look(cl)     // the seventh
	if c.queueLen() != 1 {
		t.Fatal("started too early for this test")
	}
	page, _ := c.hn.calls()
	c.look(cl)
	if c.queueLen() != 0 {
		t.Fatalf("still queued: %q", c.tb.controlsDone())
	}
	if n, _ := c.hn.calls(); n != page {
		t.Fatal("the two minute job read nCore")
	}
	c.clk.advance(clickGrace)
	c.look(cl)
	if slices.Contains(c.tb.controlsDone(), resumeCtl(1)) {
		t.Fatal("resumed during the download")
	}
	c.expectPaused(t, 1)
}

// Once a start has succeeded the slot is there, and refusals count again.
func TestRefusalsCountAgainAfterTheLateSlotCame(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(3)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 4, foreign: true})
	c.add(t, tor{n: 5, foreign: true})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 5 })
	cl := c.cleanup()
	c.click(cl, 2)
	c.look(cl)
	c.look(cl)
	if c.queueLen() != 0 {
		t.Fatalf("still queued: %q", c.tb.controlsDone())
	}
	c.setSlots(2) // something that is no torrent takes slots
	c.stop(4)
	c.add(t, tor{n: 3, queued: true, added: time.Second})
	cl.OnQueued(hashN(3), c.clk.Now())
	c.look(cl) // refused
	asked := c.tb.controlsDone()
	c.look(cl)
	c.expectControls(t, asked...)
}

// Nor does a refusal after the cleanup freed another slot that is late as well.
func TestLateSlotsAreNotCountedAsTaken(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(3)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 3, viewed: 40 * time.Hour})
	c.add(t, tor{n: 4, foreign: true})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.owes(1)
	c.owes(3)
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	cl := c.cleanup()
	c.click(cl, 2)
	c.expectPaused(t, 1)
	c.done(3)
	c.clk.advance(10 * time.Minute)
	c.click(cl, 2)
	if !slices.Contains(c.tb.controlsDone(), delCtl(3)) {
		t.Fatalf("no slot was freed: %q", c.tb.controlsDone())
	}
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 0 })
	c.look(cl)
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
}

// --- resuming ----------------------------------------------------------------

func TestNotResumedDuringTheDownload(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(9)
	for range 5 {
		c.look(cl)
	}
	c.expectControls(t)
	c.expectPaused(t, 1)
}

func TestResumedAfterTheDownload(t *testing.T) {
	for name, end := range map[string]func(c cenv){
		"finished":     func(c cenv) { c.finish(2) },
		"failed":       func(c cenv) { c.change(2, func(tr *apiTorrent) { tr.DownloadState = "failed (no seeds)" }) },
		"not active":   func(c cenv) { c.stop(2) },
		"gone":         func(c cenv) { c.remove(2) },
		"stuck so far": func(c cenv) { c.clk.advance(maxPause) },
	} {
		t.Run(name, func(t *testing.T) {
			c, cl := swapped(t)
			c.setSlots(2)
			end(c)
			c.look(cl)
			c.expectControls(t, resumeCtl(1))
			c.expectPaused(t, 1) // accepted is not yet active
			c.look(cl)
			c.expectPaused(t, 1) // one list can be stale
			c.look(cl)
			c.expectControls(t, resumeCtl(1))
			c.expectPaused(t)
			before := c.requests()
			c.look(cl)
			if c.requests() != before {
				t.Fatal("TorBox was asked although nothing is paused")
			}
		})
	}
}

// The finished download seeds and holds the slot.
func TestRefusedResumeWaitsForASlotOrAnHour(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
	for range 5 {
		c.look(cl)
	}
	c.expectControls(t, resumeCtl(1))
	c.clk.advance(resumeRetry)
	c.look(cl)
	c.expectControls(t, resumeCtl(1), resumeCtl(1))
	c.look(cl)
	c.expectControls(t, resumeCtl(1), resumeCtl(1))
	c.stop(2) // its seeding is over
	c.look(cl)
	c.expectControls(t, resumeCtl(1), resumeCtl(1), resumeCtl(1))
	c.look(cl)
	c.look(cl)
	c.expectPaused(t)
	if slices.ContainsFunc(c.tb.controlsDone(), func(s string) bool { return strings.HasPrefix(s, "stop") }) {
		t.Fatal("a torrent was stopped for a resume")
	}
}

func TestResumeRefusedForAnotherReasonIsRepeatedHourly(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.finish(2)
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"resume": "INVALID_OPERATION"} })
	c.look(cl)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
	c.clk.advance(resumeRetry)
	c.look(cl)
	c.expectControls(t, resumeCtl(1), resumeCtl(1))
	c.expectPaused(t, 1)
}

func TestAcceptedResumeThatNeverBecomesActive(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.finish(2)
	c.tb.set(func(f *fakeTorbox) { f.idleResume = true })
	for range 10 {
		c.look(cl)
	}
	c.expectControls(t, resumeCtl(1))
	c.expectPaused(t, 1)
	c.tb.set(func(f *fakeTorbox) { f.idleResume = false })
	c.clk.advance(resumeRetry)
	c.look(cl)
	c.look(cl)
	c.look(cl)
	c.expectControls(t, resumeCtl(1), resumeCtl(1))
	c.expectPaused(t)
}

// No clear answer: asking again is harmless, and the pause stays until the
// torrent is seen active.
func TestLostResumeAnswer(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.finish(2)
	c.tb.set(func(f *fakeTorbox) { f.lostAnswer = map[string]bool{"resume": true} })
	c.look(cl)
	c.expectPaused(t, 1)
	c.look(cl)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
	c.expectPaused(t)
}

// Torrents that may still owe seeding first, then the longest paused; after a
// refusal for want of a slot the others wait as well.
func TestResumeOrder(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(2)
	c.add(t, tor{n: 1, passive: true, seedDone: time.Hour})
	c.add(t, tor{n: 3, passive: true})
	c.add(t, tor{n: 4, passive: true})
	c.add(t, tor{n: 5, passive: true})
	for n, ago := range map[int]time.Duration{1: 9 * time.Hour, 3: 2 * time.Hour, 4: 3 * time.Hour, 5: time.Hour} {
		c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = ?, seed_paused_for = 'x', seed_paused_id = torbox_id WHERE info_hash = ?`, epoch.Add(-ago).UnixMilli(), hashN(n))
	}
	cl := c.cleanup()
	c.look(cl)
	want := []string{resumeCtl(4), resumeCtl(3), resumeCtl(5)} // the last is refused
	c.expectControls(t, want...)
	c.look(cl)
	c.look(cl)
	c.expectControls(t, want...)
	c.expectPaused(t, 1, 5)
	c.stop(4)
	c.look(cl)
	c.expectControls(t, append(want, resumeCtl(5), resumeCtl(1))...)
}

func TestClickedEntryGoesBeforeAResume(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"stop_seeding": "INVALID_OPERATION"} })
	c.click(cl, 3) // no slot, and none can be made
	want := []string{"queue-start:903", "stop_seeding:5"}
	c.expectControls(t, want...)
	c.look(cl)
	c.expectControls(t, want...) // no resume while it waits
	c.stop(2)
	c.look(cl) // one slot: the click gets it
	want = append(want, "queue-start:903")
	c.expectControls(t, want...)
	c.look(cl)
	want = append(want, resumeCtl(1))
	c.expectControls(t, want...)
	if c.queueLen() != 0 {
		t.Fatal("still queued")
	}
	c.expectPaused(t, 1)
}

// TorBox may refuse a click for good. The seeding does not wait for ever.
func TestAStuckClickHoldsUpAResumeForADay(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.finish(2)
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.controlErr = map[string]string{"queue-start": "MONTHLY_LIMIT"} })
	c.click(cl, 3)
	c.look(cl)
	if slices.Contains(c.tb.controlsDone(), resumeCtl(1)) {
		t.Fatal("resumed before the click")
	}
	c.clk.advance(maxPause)
	c.look(cl)
	if !slices.Contains(c.tb.controlsDone(), resumeCtl(1)) {
		t.Fatal("not resumed")
	}
}

// An entry that nobody clicked holds up nothing.
func TestOtherQueueEntriesDoNotHoldUpAResume(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.finish(2)
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
}

func TestRestartStillResumes(t *testing.T) {
	c, _ := swapped(t)
	cl := c.cleanup() // nothing in memory
	c.look(cl)
	c.expectControls(t)
	c.setSlots(2)
	c.finish(2)
	cl = c.cleanup()
	c.look(cl)
	c.look(cl)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
	c.expectPaused(t)
}

// The cleanup would stop it again on its next run. It stays paused, for nCore
// may list it as owing after all.
func TestADoneSeriesIsNotResumed(t *testing.T) {
	for name, tc := range map[string]struct {
		video, set string
		resumed    bool
	}{
		"done series":           {"tt2:1:1", ``, false},
		"unknown video":         {"-", ``, false},
		"done film":             {"tt1", ``, true},
		"stopping is off":       {"tt2:1:1", `UPDATE configuration SET torbox_cleanup_stop_seeding_series = 0`, true},
		"cleanup is off":        {"tt2:1:1", `UPDATE configuration SET delete_after_hitnrun = 0`, true},
		"target is local":       {"tt2:1:1", `UPDATE configuration SET download_target = 'local'`, true},
		"cleanup out of range":  {"tt2:1:1", `UPDATE configuration SET torbox_cleanup_film_keep_hours = 0`, true},
		"series that still owe": {"tt2:1:1", `UPDATE torbox_torrents SET seed_done_at = NULL`, true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, tor{n: 1, video: tc.video, passive: true, seedDone: time.Hour})
			c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = ?, seed_paused_for = 'x', seed_paused_id = torbox_id`, epoch.Add(-time.Hour).UnixMilli())
			if tc.set != "" {
				c.mustExec(t, tc.set)
			}
			before := c.requests()
			c.look(c.cleanup())
			c.expectPaused(t, 1)
			if tc.resumed {
				c.expectControls(t, resumeCtl(1))
			} else if c.requests() != before {
				t.Fatal("TorBox was asked for nothing")
			}
		})
	}
}

// The pause does not keep the cleanup from its normal rules.
func TestAPausedDoneSeriesIsCleanedUp(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "tt2:1:1", passive: true, seedDone: time.Hour})
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = ?, seed_paused_for = 'x', seed_paused_id = torbox_id`, epoch.Add(-time.Hour).UnixMilli())
	c.done(1)
	cl := c.cleanup()
	c.mustRun(t)
	c.look(cl)
	c.expectControls(t)
	c.clk.advance(15 * day * time.Second)
	c.mustRun(t)
	c.expectControls(t, delCtl(1))
	if c.row(t, hashN(1)).found {
		t.Fatal("the row is still there")
	}
}

// nCore says that it owes after all: the stored answer goes, and it is resumed.
func TestAPausedSeriesThatOwesAgainIsResumed(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, video: "tt2:1:1", passive: true, seedDone: time.Hour})
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = ?, seed_paused_for = 'x', seed_paused_id = torbox_id`, epoch.Add(-time.Hour).UnixMilli())
	c.owes(1)
	c.clk.advance(15 * day * time.Second)
	c.mustRun(t)
	c.look(c.cleanup())
	c.expectControls(t, resumeCtl(1))
}

// --- doubts keep the pause ---------------------------------------------------

func TestListErrorsKeepThePause(t *testing.T) {
	for name, set := range map[string]func(*fakeTorbox){
		"mylist": func(f *fakeTorbox) { f.listErr = "RATE_LIMIT_EXCEEDED" },
		"queue":  func(f *fakeTorbox) { f.queueErr = "RATE_LIMIT_EXCEEDED" },
	} {
		t.Run(name, func(t *testing.T) {
			c, cl := swapped(t)
			c.remove(1)
			c.remove(2)
			c.tb.set(set)
			for range 3 {
				c.clk.advance(2 * time.Hour)
				c.look(cl)
			}
			c.expectControls(t)
			c.expectPaused(t, 1)
		})
	}
}

// A list can lack a torrent that is there, and the API key can be another
// account's for days: only one that stays missing is gone.
func TestAPauseEndsWhenTheTorrentStaysGone(t *testing.T) {
	c, cl := swapped(t)
	var saved apiTorrent
	c.change(1, func(tr *apiTorrent) { saved = *tr })
	c.remove(1)
	for range 6 {
		c.clk.advance(day * time.Second)
		c.look(cl)
	}
	c.expectPaused(t, 1)
	c.stop(2)
	c.tb.put(saved) // there after all
	c.setSlots(0)
	c.look(cl)
	c.remove(1)
	c.clk.advance(2 * goneAfter)
	c.look(cl)
	c.clk.advance(goneAfter - time.Minute)
	cl.resumeJob(context.Background())
	c.expectPaused(t, 1) // the week starts again
	c.look(cl)
	c.expectPaused(t)
	c.expectControls(t, resumeCtl(1)) // refused, while it was there
}

// An account without any torrent: more likely a wrong answer or another key.
func TestAnEmptyListIsNoProofThatATorrentIsGone(t *testing.T) {
	c, cl := swapped(t)
	c.remove(1)
	c.clk.advance(6 * day * time.Second)
	c.look(cl)
	var all map[int64]apiTorrent
	c.tb.set(func(f *fakeTorbox) { all, f.torrents = f.torrents, map[int64]apiTorrent{} })
	for range 30 {
		c.clk.advance(day * time.Second)
		c.look(cl)
	}
	c.tb.set(func(f *fakeTorbox) { f.torrents = all })
	c.look(cl)
	c.expectPaused(t, 1) // the empty lists did not count
	c.clk.advance(goneAfter)
	c.look(cl)
	c.expectPaused(t)
	c.expectControls(t)
}

func TestAPausedTorrentInTheQueueIsNotGone(t *testing.T) {
	c, cl := swapped(t)
	c.remove(1)
	c.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{{ID: 77, Hash: hashN(1)}} })
	for range 3 {
		c.clk.advance(2 * goneAfter)
		c.look(cl)
	}
	c.expectPaused(t, 1)
}

func TestPauseFromTheFutureIsResumed(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(2)
	c.finish(2)
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = ? WHERE info_hash = ?`, epoch.Add(1000*time.Hour).UnixMilli(), hashN(1))
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
}

// --- another copy ------------------------------------------------------------

// Somebody deleted the paused torrent and added it again. That copy is not the
// addon's to resume.
func TestAnotherCopyIsNotResumed(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.setSlots(9)
	c.remove(1)
	c.tb.put(apiTorrent{ID: 900, Hash: hashN(1), DownloadFinished: true})
	c.look(cl)
	c.expectControls(t)
	c.change(1, func(tr *apiTorrent) { tr.Active = true })
	for range 3 {
		c.look(cl)
	}
	c.expectPaused(t, 1)
}

// The addon knows a new copy by its TorBox id.
func TestANewCopyIsNotPaused(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		renew func(c cenv) error
		keeps bool
	}{
		"upload, no answer yet": {func(c cenv) error { return c.store.claim(ctx, hashN(1), sourceID) }, true},
		"upload, new id": {func(c cenv) error {
			return cmp.Or(c.store.claim(ctx, hashN(1), sourceID), c.store.setTorboxID(ctx, hashN(1), 55))
		}, false},
		"upload, the old id": {func(c cenv) error {
			return cmp.Or(c.store.claim(ctx, hashN(1), sourceID), c.store.setTorboxID(ctx, hashN(1), 101))
		}, true},
		"relink": {func(c cenv) error {
			return c.store.relink(ctx, hashN(1), 101, c.row(t, hashN(1)).createdAt, 55)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := swapped(t)
			if err := tc.renew(c); err != nil {
				t.Fatal(err)
			}
			if tc.keeps {
				c.expectPaused(t, 1)
			} else {
				c.expectPaused(t)
			}
		})
	}
}

// ownPaused is ownReal with the torrent paused. It then hides it from TorBox's
// answers and returns it.
func (c cenv) ownPaused(t *testing.T) (hidden apiTorrent) {
	t.Helper()
	c.ownReal(t, "tt1", false)
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = 5, seed_paused_for = 'x', seed_paused_id = 7`)
	c.tb.set(func(f *fakeTorbox) {
		hidden = f.torrents[7]
		hidden.Active = false
		delete(f.torrents, 7)
	})
	return hidden
}

// expectStillPaused checks the row of ownPaused, and that the job resumes it.
func (c cenv) expectStillPaused(t *testing.T) {
	t.Helper()
	if r := c.row(t, infoHash); r.added != 1 || r.pausedAt.Int64 != 5 || r.pausedFor.String != "x" || r.pausedID.Int64 != 7 {
		t.Fatalf("row = %+v", r)
	}
	c.look(c.cleanup())
	c.expectControls(t, "resume:7")
}

// Two wrong answers hid the paused torrent, so it was uploaded again. TorBox
// knows better.
func TestADuplicateUploadOfAPausedTorrentKeepsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	hidden := c.ownPaused(t)
	created := c.row(t, infoHash).createdAt
	c.tb.set(func(f *fakeTorbox) { f.appearOnCreate = &hidden })
	res, err := c.store.Ensure(context.Background(), infoHash, sourceID, true)
	if err != nil || res.Torrent == nil || res.Torrent.ID != 7 {
		t.Fatalf("got %+v, %v", res, err)
	}
	if r := c.row(t, infoHash); r.id != 7 || r.createdAt != created {
		t.Fatalf("row = %+v", r)
	}
	c.expectStillPaused(t)
}

func TestADuplicateAnswerWithoutTheTorrentKeepsThePause(t *testing.T) {
	for name, listErr := range map[string]string{"still hidden": "", "list fails": "RATE_LIMIT_EXCEEDED"} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			hidden := c.ownPaused(t)
			gate := make(chan struct{})
			c.tb.set(func(f *fakeTorbox) { f.createErr, f.gate = "DOWNLOAD_EXISTS", gate })
			done := make(chan error)
			go func() {
				_, err := c.store.Ensure(context.Background(), infoHash, sourceID, true)
				done <- err
			}()
			for c.tb.uploadCount() == 0 {
				runtime.Gosched()
			}
			c.tb.set(func(f *fakeTorbox) { f.listErr = listErr })
			close(gate)
			if err := <-done; err == nil {
				t.Fatal("want an error")
			}
			c.tb.set(func(f *fakeTorbox) { f.listErr = "" })
			c.tb.put(hidden)
			c.expectStillPaused(t)
		})
	}
}

// Somebody else's queue entry says nothing about the stopped copy, which may be
// there after all. Once the entry is a torrent, the row is given up as ever.
func TestAQueueEntryKeepsThePauseOfTheStoppedTorrent(t *testing.T) {
	for name, duringUpload := range map[string]bool{"found before the upload": false, "found by a duplicate answer": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c := newCleanupEnv(t)
			hidden := c.ownPaused(t)
			before := c.row(t, infoHash)
			enqueue := func() {
				c.tb.set(func(f *fakeTorbox) { f.queue = append(f.queue, apiQueued{ID: 77, Hash: infoHash, Name: movieName}) })
			}
			if duringUpload {
				gate := make(chan struct{})
				c.tb.set(func(f *fakeTorbox) { f.createErr, f.gate = "DOWNLOAD_EXISTS", gate })
				go func() {
					for c.tb.uploadCount() == 0 {
						runtime.Gosched()
					}
					enqueue()
					close(gate)
				}()
			} else {
				enqueue()
			}
			res, err := c.store.Ensure(ctx, infoHash, sourceID, true)
			if err != nil || res.QueuedID != 77 {
				t.Fatalf("got %+v, %v", res, err)
			}
			if got := c.row(t, infoHash); got != before {
				t.Fatalf("row = %+v, want %+v", got, before)
			}
			// The click still starts the entry.
			cl := c.cleanup()
			cl.OnQueued(infoHash, c.clk.Now())
			cl.job(ctx)
			c.expectControls(t, "queue-start:77")
			if duringUpload {
				c.tb.set(func(f *fakeTorbox) { f.torrents = map[int64]apiTorrent{60: {ID: 60, Hash: infoHash, Active: true}} })
				if _, err := c.store.Ensure(ctx, infoHash, sourceID, true); err != nil {
					t.Fatal(err)
				}
				if r := c.row(t, infoHash); r.id != 60 || r.added != 0 || r.pausedAt.Valid {
					t.Fatalf("row = %+v", r)
				}
				return
			}
			c.tb.set(func(f *fakeTorbox) { f.torrents, f.controls = map[int64]apiTorrent{7: hidden}, nil })
			c.expectStillPaused(t)
		})
	}
}

func TestALostUploadAnswerKeepsThePauseOfTheSameTorrent(t *testing.T) {
	for name, play := range map[string]bool{"found by a play": true, "found by the job": false} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			hidden := c.ownPaused(t)
			c.tb.set(func(f *fakeTorbox) { f.dropCreate = true })
			if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
				t.Fatal("want an error")
			}
			c.tb.set(func(f *fakeTorbox) { f.dropCreate = false })
			c.tb.put(hidden)
			if play {
				if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
					t.Fatal(err)
				}
			}
			c.expectStillPaused(t)
		})
	}
}

func TestALostUploadAnswerEndsThePauseWhenItIsANewCopy(t *testing.T) {
	c := newCleanupEnv(t)
	c.ownPaused(t)
	c.tb.set(func(f *fakeTorbox) { f.dropCreate = true })
	if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	c.tb.put(apiTorrent{ID: 60, Hash: infoHash, Name: movieName, Active: true})
	if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
		t.Fatal(err)
	}
	if r := c.row(t, infoHash); r.id != 60 || r.added != 1 || r.pausedAt.Valid || r.pausedFor.Valid || r.pausedID.Valid {
		t.Fatalf("row = %+v", r)
	}
}

// The cleanup forgets an upload that never showed up, but not the pause of the
// copy from before.
func TestALostUploadIsForgottenWithoutThePause(t *testing.T) {
	c := newCleanupEnv(t)
	hidden := c.ownPaused(t)
	c.tb.set(func(f *fakeTorbox) { f.dropCreate = true })
	if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	c.mustRun(t)
	c.clk.advance(2 * lostAfter)
	c.mustRun(t)
	if r := c.row(t, infoHash); r.id != 7 {
		t.Fatalf("row = %+v", r)
	}
	c.tb.put(hidden)
	c.expectStillPaused(t)
}

// An upload that TorBox refused leaves everything as it was.
func TestARefusedUploadKeepsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.ownReal(t, "tt1", false)
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = 5, seed_paused_for = 'x', seed_paused_id = 7`)
	c.tb.set(func(f *fakeTorbox) { clear(f.torrents); f.createErr = "RATE_LIMIT_EXCEEDED" })
	if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	if r := c.row(t, infoHash); r.id != 7 || r.pausedAt.Int64 != 5 || r.pausedFor.String != "x" {
		t.Fatalf("row = %+v", r)
	}
}

// --- who is asked ------------------------------------------------------------

func TestNoCallWithoutPausedTorrents(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day, foreign: true})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	cl := c.cleanup()
	c.click(cl, 2) // refused, and still wanted
	before := c.requests()
	c.look(cl)
	if c.requests() != before {
		t.Fatal("TorBox was asked")
	}
}

// The addon stopped it, so it starts it again, but does nothing else.
func TestLocalTargetOnlyResumes(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.setSlots(9)
	c.add(t, tor{n: 3, queued: true, added: time.Minute})
	cl.OnQueued(hashN(3), c.clk.Now()) // from before the switch
	c.mustExec(t, `UPDATE configuration SET download_target = 'local'`)
	page, _ := c.hn.calls()
	before := c.requests()
	if res, err := c.store.pauseSeeding(context.Background(), hashN(3), func(string) bool { return false }); err != nil || res != nothingToPause {
		t.Fatalf("pauseSeeding = %v, %v", res, err)
	}
	cl.job(context.Background())
	if c.requests() != before {
		t.Fatal("TorBox was asked")
	}
	for range 3 {
		c.look(cl)
	}
	c.expectControls(t, resumeCtl(1))
	c.expectPaused(t)
	if n, _ := c.hn.calls(); n != page {
		t.Fatal("nCore was asked")
	}
}

// A download that went to TorBox goes on there.
func TestLocalTargetWaitsForTheDownload(t *testing.T) {
	c, cl := swapped(t)
	c.setSlots(9)
	c.mustExec(t, `UPDATE configuration SET download_target = 'local'`)
	c.look(cl)
	c.expectControls(t)
	c.finish(2)
	c.look(cl)
	c.expectControls(t, resumeCtl(1))
}

func TestWithoutAKeyThePauseWaitsSilently(t *testing.T) {
	for _, target := range []string{"local", "torbox"} {
		t.Run(target, func(t *testing.T) {
			c, cl := swapped(t)
			c.finish(2)
			c.setSlots(9)
			c.mustExec(t, `UPDATE configuration SET download_target = ?, torbox_api_key = NULL`, target)
			var buf bytes.Buffer
			var mu sync.Mutex
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			before := c.requests()
			c.look(cl)
			mu.Lock()
			logs := buf.String()
			mu.Unlock()
			if c.requests() != before || logs != "" {
				t.Fatalf("%d requests, log %s", c.requests()-before, logs)
			}
			c.expectPaused(t, 1)
			c.mustExec(t, `UPDATE configuration SET torbox_api_key = ?`, apiKey)
			c.look(cl)
			c.expectControls(t, resumeCtl(1))
		})
	}
}

func TestPauseLogsNamesNeverTheKey(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	c, cl := swapped(t)
	c.finish(2)
	c.look(cl)
	c.setSlots(2)
	c.clk.advance(resumeRetry)
	c.look(cl)
	c.look(cl)
	c.look(cl)
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	for _, want := range []string{`msg="Paused seeding to make room" name=Torrent.1 for=Torrent.2`, "No free slot", `msg="Seeding again" name=Torrent.1`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, apiKey) || strings.Contains(logs, "http") {
		t.Errorf("log leaks a key or URL:\n%s", logs)
	}
}

// --- the two jobs ------------------------------------------------------------

func TestTheTwoJobsNeverOverlap(t *testing.T) {
	c, cl := swapped(t)
	c.finish(2)
	c.setSlots(2)
	during := false
	c.add(t, tor{n: 4, viewed: 40 * time.Hour}) // makes the cleanup read nCore's page
	c.hn.afterStatus = func() {
		during = true
		before := c.requests()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); cl.resumeJob(ctx) }()
		for range 1000 {
			runtime.Gosched()
		}
		if c.requests() != before {
			t.Error("the resume job ran during the cleanup")
		}
		cancel() // waiting for its turn does not hold up a shutdown
		<-done
	}
	cl.job(context.Background())
	if !during {
		t.Fatal("the cleanup never read nCore's page")
	}
	c.expectControls(t)
}

func TestShutdownWhileWaitingForTheSlot(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	c.tb.set(func(f *fakeTorbox) { f.lateSlots = 1000 })
	cl := c.cleanup()
	cl.slotWait = time.Hour
	cl.OnQueued(hashN(2), c.clk.Now())
	cl.start(context.Background())
	want := []string{startCtl, stopCtl(1), startCtl}
	deadline := time.Now().Add(20 * time.Second)
	for !slices.Equal(c.tb.controlsDone(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("TorBox was asked %q", c.tb.controlsDone())
		}
		runtime.Gosched()
	}
	select {
	case <-cl.Stop().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the jobs did not end")
	}
	c.expectControls(t, want...)
	c.expectPaused(t, 1) // the next start of the addon resumes it
}

func TestStopWaitsForTheResumeJob(t *testing.T) {
	cl := newCleanupEnv(t).cleanup()
	running, release := make(chan struct{}), make(chan struct{})
	cl.resumer = newRunner(func(context.Context) { close(running); <-release }, time.Hour)
	cl.start(context.Background())
	<-running
	stopped := cl.Stop()
	<-cl.r.stop() // the cleanup has ended
	for range 1000 {
		runtime.Gosched()
	}
	if stopped.Err() != nil {
		t.Error("done while the resume job runs")
	}
	close(release)
	select {
	case <-stopped.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the jobs did not end")
	}
}

// The shutdown breaks off the stop itself: TorBox may have carried it out.
func TestShutdownDuringTheStopKeepsThePause(t *testing.T) {
	c := newCleanupEnv(t)
	c.setSlots(1)
	c.add(t, tor{n: 1, eta: day})
	c.add(t, tor{n: 2, queued: true, added: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	c.tb.set(func(f *fakeTorbox) {
		f.beforeControl = func(op string) {
			if op == "stop_seeding" {
				cancel()
			}
		}
	})
	cl := c.cleanup()
	cl.OnQueued(hashN(2), c.clk.Now())
	cl.job(ctx)
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("no stop was sent")
	}
	c.expectPaused(t, 1)
}

// --- the admin list ----------------------------------------------------------

func TestStatsPausedState(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, passive: true})
	c.add(t, tor{n: 2})                // stored as paused, but seeding
	c.add(t, tor{n: 3, passive: true}) // stopped for another reason
	c.mustExec(t, `UPDATE torbox_torrents SET seed_paused_at = 5, seed_paused_for = 'x', seed_paused_id = torbox_id WHERE info_hash != ?`, hashN(3))
	got, err := c.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, sum := range got {
		states[sum.InfoHash] = sum.State
	}
	if states[hashN(1)] != "paused" || states[hashN(2)] != "seeding" || states[hashN(3)] != "finished" {
		t.Fatalf("states = %v", states)
	}
}
