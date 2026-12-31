package torboxstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
)

// row is a torbox_torrents row as the cleanup reads it.
type row struct {
	found                bool
	id, createdAt, added int64
	ncoreID, lastVideo   sql.NullString
	seedDone, lastPlayed sql.NullInt64
	pausedAt             sql.NullInt64
	pausedFor            sql.NullString
	pausedID             sql.NullInt64
}

func (e env) row(t *testing.T, hash string) row {
	t.Helper()
	var r row
	err := e.db.QueryRow(`SELECT torbox_id, CAST(created_at AS INTEGER), added_by_addon, ncore_id, last_video_id, seed_done_at, last_played_at,
			seed_paused_at, seed_paused_for, seed_paused_id
		FROM torbox_torrents WHERE info_hash = ?`, hash).Scan(&r.id, &r.createdAt, &r.added, &r.ncoreID, &r.lastVideo, &r.seedDone, &r.lastPlayed,
		&r.pausedAt, &r.pausedFor, &r.pausedID)
	if errors.Is(err, sql.ErrNoRows) {
		return row{}
	}
	if err != nil {
		t.Fatal(err)
	}
	r.found = true
	return r
}

func (e env) insertRow(t *testing.T, hash string, id, createdAt, added int64) {
	t.Helper()
	if _, err := e.db.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, created_at, added_by_addon) VALUES (?, ?, ?, ?)`, hash, id, createdAt, added); err != nil {
		t.Fatal(err)
	}
}

func TestUploadMarksTheRowAsTheAddons(t *testing.T) {
	e := newEnv(t)
	before := time.Now().UnixMilli()
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
	r := e.row(t, infoHash)
	if !r.found || r.id != 5 || r.added != 1 || r.ncoreID.String != sourceID || r.createdAt < before || r.seedDone.Valid {
		t.Fatalf("row = %+v", r)
	}
}

// The row is there before TorBox answers, so an upload whose answer is lost
// still counts as the addon's.
func TestUploadWithLostAnswerStillCountsAsTheAddons(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.dropCreate = true })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	if r := e.row(t, infoHash); !r.found || r.id != 0 || r.added != 1 {
		t.Fatalf("row = %+v", r)
	}
}

func TestRefusedUploadLeavesNoRow(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	if r := e.row(t, infoHash); r.found {
		t.Fatalf("row = %+v", r)
	}
}

func TestRefusedUploadRestoresTheOldRow(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, infoHash, 5, 1000, 0) // somebody else's, gone from the account
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	if r := e.row(t, infoHash); r.id != 5 || r.added != 0 {
		t.Fatalf("row = %+v", r)
	}
}

// Found on the account: nothing is uploaded and the torrent is not the addon's.
func TestFoundTorrentGetsAForeignRow(t *testing.T) {
	t.Run("active", func(t *testing.T) {
		e := newEnv(t)
		e.tb.put(apiTorrent{ID: 8, Hash: strings.ToUpper(infoHash), Name: movieName})
		res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true)
		if err != nil || res.Torrent == nil || res.Torrent.ID != 8 {
			t.Fatalf("got %+v, %v", res, err)
		}
		if e.tb.uploadCount() != 0 || e.nc.downloads.Load() != 0 {
			t.Fatal("uploaded")
		}
		if r := e.row(t, infoHash); !r.found || r.id != 8 || r.added != 0 || r.ncoreID.Valid {
			t.Fatalf("row = %+v", r)
		}
	})
	t.Run("queued", func(t *testing.T) {
		e := newEnv(t)
		e.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{{ID: 33, Hash: infoHash}} })
		res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true)
		if err != nil || res != (Result{QueuedID: 33}) || e.tb.uploadCount() != 0 {
			t.Fatalf("got %+v, %v", res, err)
		}
		if r := e.row(t, infoHash); !r.found || r.id != 0 || r.added != 0 {
			t.Fatalf("row = %+v", r)
		}
	})
	// A row without an id is of a queued torrent TorBox has started since: who
	// added it stays, and its age counts from now.
	t.Run("a row without an id gets it", func(t *testing.T) {
		for _, added := range []int64{0, 1} {
			e := newEnv(t)
			before := time.Now().UnixMilli()
			e.insertRow(t, infoHash, 0, 1000, added)
			e.tb.put(apiTorrent{ID: 8, Hash: infoHash, Name: movieName})
			if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
				t.Fatal(err)
			}
			if r := e.row(t, infoHash); r.id != 8 || r.added != added || r.createdAt < before {
				t.Fatalf("added %d: row = %+v", added, r)
			}
		}
	})
}

func TestUploadOfAGoneForeignTorrentBecomesTheAddons(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, infoHash, 4, 1000, 0)
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, infoHash); r.added != 1 || r.id != 5 {
		t.Fatalf("row = %+v", r)
	}
}

// Somebody adds it between the lookup and the upload: not the addon's, unless
// it can be an earlier upload of the addon that never got its id.
func TestDuplicateAnswerMeansSomebodyElseAddedIt(t *testing.T) {
	other := &apiTorrent{ID: 11, Hash: strings.ToUpper(infoHash), Name: movieName, DownloadState: "downloading", Files: []apiFile{}}
	t.Run("no row", func(t *testing.T) {
		e := newEnv(t)
		e.tb.set(func(f *fakeTorbox) { f.appearOnCreate = other })
		res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true)
		if err != nil || res.Torrent == nil || res.Torrent.ID != 11 {
			t.Fatalf("got %+v, %v", res, err)
		}
		if r := e.row(t, infoHash); r.id != 11 || r.added != 0 {
			t.Fatalf("row = %+v", r)
		}
	})
	t.Run("row of a foreign torrent", func(t *testing.T) {
		e := newEnv(t)
		e.insertRow(t, infoHash, 4, 1000, 0)
		e.tb.set(func(f *fakeTorbox) { f.appearOnCreate = other })
		if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
			t.Fatal(err)
		}
		if r := e.row(t, infoHash); r.id != 11 || r.added != 0 {
			t.Fatalf("row = %+v", r)
		}
	})
	// The addon's torrent 4 is gone; torrent 11 is another copy.
	t.Run("row of a gone copy of the addon's", func(t *testing.T) {
		e := newEnv(t)
		e.insertRow(t, infoHash, 4, 1000, 1)
		e.tb.set(func(f *fakeTorbox) { f.appearOnCreate = other })
		if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
			t.Fatal(err)
		}
		if r := e.row(t, infoHash); r.id != 11 || r.added != 0 {
			t.Fatalf("row = %+v", r)
		}
	})
	// An earlier upload of the addon whose answer was lost.
	t.Run("row of the addon's without an id", func(t *testing.T) {
		e := newEnv(t)
		e.insertRow(t, infoHash, 0, 1000, 1)
		e.tb.set(func(f *fakeTorbox) { f.appearOnCreate = other })
		if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
			t.Fatal(err)
		}
		if r := e.row(t, infoHash); r.id != 11 || r.added != 1 {
			t.Fatalf("row = %+v", r)
		}
	})
}

func TestReuploadResetsSeedDoneAndCreatedAt(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, infoHash, 4, 1000, 1)
	if _, err := e.db.Exec(`UPDATE torbox_torrents SET seed_done_at = 2000, last_video_id = 'tt1'`); err != nil {
		t.Fatal(err)
	}
	// The torrent was deleted from TorBox: id 4 is gone, so it is uploaded again.
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
	r := e.row(t, infoHash)
	if r.seedDone.Valid || r.createdAt <= 1000 || r.lastVideo.String != "tt1" {
		t.Fatalf("row = %+v", r)
	}
}

// The id in a play request is only the caller's word, and it decides which
// hit'n'run row allows a delete.
func TestPlayNeverStoresTheRequestsNcoreID(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, infoHash, 5, 1000, 1)
	e.tb.put(apiTorrent{ID: 5, Hash: infoHash, Name: movieName})
	for _, allowUpload := range []bool{false, true} {
		if _, err := e.store.Ensure(context.Background(), infoHash, "777", allowUpload); err != nil {
			t.Fatal(err)
		}
	}
	if r := e.row(t, infoHash); r.ncoreID.Valid {
		t.Fatalf("stored %q", r.ncoreID.String)
	}
}

func TestSetLastVideo(t *testing.T) {
	e := newEnv(t)
	before := time.Now().UnixMilli()
	e.insertRow(t, infoHash, 5, 1000, 1)
	for _, id := range []string{"tt1:2:3", "", "tt9"} {
		if err := e.store.SetLastVideo(context.Background(), strings.ToUpper(infoHash), id); err != nil {
			t.Fatal(err)
		}
	}
	if r := e.row(t, infoHash); r.lastVideo.String != "tt9" || r.lastPlayed.Int64 < before {
		t.Fatalf("row = %+v", r)
	}
	if err := e.store.SetLastVideo(context.Background(), "unknown", "tt1"); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, "unknown"); r.found {
		t.Fatal("a row appeared")
	}
}

// A lookup, and a failing lookup, never write.
func TestLookupOnlyWritesNothing(t *testing.T) {
	e := newEnv(t)
	e.tb.put(apiTorrent{ID: 8, Hash: infoHash, Name: movieName})
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, false); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, infoHash); r.found {
		t.Fatalf("row = %+v", r)
	}
}

// A gateway can fail after TorBox accepted the upload, so only TorBox's own
// refusal proves that the torrent is not on the account.
func TestGatewayErrorOnUploadStillCountsAsTheAddons(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createAnswer = gatewayTimeout })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	if r := e.row(t, infoHash); !r.found || r.id != 0 || r.added != 1 {
		t.Fatalf("row after the 504 = %+v", r)
	}
	if res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil || res.Torrent == nil {
		t.Fatalf("got %+v, %v", res, err)
	}
	if r := e.row(t, infoHash); r.id != 5 || r.added != 1 {
		t.Fatalf("row after the next play = %+v", r)
	}
	if n := e.tb.uploadCount(); n != 1 {
		t.Fatalf("uploads = %d", n)
	}
}

// The addon's copy went away and somebody added the same torrent by hand: it
// has another id, or waits in the queue.
func TestPlayOfAnotherCopyGivesUpTheRow(t *testing.T) {
	for name, set := range map[string]func(*fakeTorbox){
		"active": func(f *fakeTorbox) {
			f.torrents[777] = apiTorrent{ID: 777, Hash: strings.ToUpper(infoHash), Name: movieName, DownloadFinished: true, Active: true, Files: []apiFile{}}
		},
		"queued": func(f *fakeTorbox) { f.queue = []apiQueued{{ID: 33, Hash: infoHash}} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			before := time.Now().UnixMilli()
			e.insertRow(t, infoHash, 5, 1000, 1)
			if _, err := e.db.Exec(`UPDATE torbox_torrents SET seed_done_at = 2000`); err != nil {
				t.Fatal(err)
			}
			e.tb.set(set)
			if res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil || res.Missing() {
				t.Fatalf("got %+v, %v", res, err)
			}
			if e.tb.uploadCount() != 0 {
				t.Fatal("uploaded")
			}
			if r := e.row(t, infoHash); r.added != 0 || r.seedDone.Valid || r.id == 5 || r.createdAt < before {
				t.Fatalf("row = %+v", r)
			}
		})
	}
}

// The error text quotes the torrent's name, which says nothing about why
// TorBox refused it.
func TestTorrentNameDoesNotReadAsADuplicate(t *testing.T) {
	e := newEnv(t)
	e.nc.name = "eXistenZ.1999"
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	// Only the lookup before the upload: a duplicate is looked up once more.
	if n := e.tb.listCount(); n != 1 {
		t.Fatalf("mylist was read %d times, want 1", n)
	}
}

// --- rows from before the migration ------------------------------------------

// The old release also wrote a row for a torrent that was on the account
// already. TorBox's created_at tells them apart: such a torrent is older than
// its row.
func TestOldRowBelongsToWhoeverAddedTheTorrent(t *testing.T) {
	const age = 48 * time.Hour // of the row
	ago := func(d time.Duration) string { return epoch.Add(-d).Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		created, cached any
		addons          bool
	}{
		"added seconds before the row":       {ago(age + 20*time.Second), nil, true},
		"added ten minutes before the row":   {ago(age + 10*time.Minute), nil, true},
		"added a little earlier still":       {ago(age + 10*time.Minute + time.Second), nil, false},
		"added a month before the row":       {ago(30 * 24 * time.Hour), nil, false},
		"cached after the row, added before": {ago(30 * 24 * time.Hour), ago(30 * time.Hour), false},
		"uploaded again later":               {ago(30 * time.Hour), nil, true},
		"no time":                            {nil, nil, false},
		"only the cache time":                {nil, ago(30 * time.Hour), false},
		"unreadable time":                    {"yesterday", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			old := func(t *testing.T) cenv {
				c := newCleanupEnv(t)
				c.add(t, tor{n: 1, added: age, oldRow: true, createdAt: tc.created, cachedAt: tc.cached})
				c.done(1)
				return c
			}
			count, controls := 0, []string{}
			if tc.addons {
				count, controls = 1, []string{delCtl(1)}
			}
			t.Run("cleanup", func(t *testing.T) {
				c := old(t)
				c.mustRun(t)
				c.expectControls(t, controls...)
			})
			t.Run("admin lists", func(t *testing.T) {
				c := old(t)
				if list, err := c.store.Unnecessary(context.Background()); err != nil || len(list) != count {
					t.Errorf("unnecessary = %v, %v", list, err)
				}
				c = old(t)
				if list, err := c.store.Stats(context.Background()); err != nil || len(list) != count {
					t.Errorf("stats = %v, %v", list, err)
				}
				c.expectControls(t)
			})
			t.Run("manual delete", func(t *testing.T) {
				c := old(t)
				err := c.store.Delete(context.Background(), hashN(1))
				var he *httpx.Error
				if tc.addons != (err == nil) || err != nil && (!errors.As(err, &he) || he.Status != 404) {
					t.Errorf("Delete = %v", err)
				}
				c.expectControls(t, controls...)
			})
		})
	}
}

// The verdict is stored: it does not change with what happens to the row later.
func TestOldRowIsJudgedOnce(t *testing.T) {
	for _, addons := range []bool{true, false} {
		c := newCleanupEnv(t)
		created := epoch.Add(-48 * time.Hour)
		if !addons {
			created = created.Add(-24 * time.Hour)
		}
		c.add(t, tor{n: 1, oldRow: true, createdAt: created.Format(time.RFC3339)})
		if _, err := c.store.Stats(context.Background()); err != nil {
			t.Fatal(err)
		}
		want := int64(0)
		if addons {
			want = 1
		}
		if r := c.row(t, hashN(1)); r.added != want || r.createdAt != epoch.Add(-48*time.Hour).UnixMilli() {
			t.Errorf("row = %+v, want added %d", r, want)
		}
	}
}

func TestOldQueuedRowIsJudgedByTheQueueTime(t *testing.T) {
	for name, tc := range map[string]struct {
		queuedAt string
		removed  bool
	}{
		"queued with the row": {epoch.Add(-48 * time.Hour).Format(time.RFC3339), true},
		"queued long before":  {epoch.Add(-90 * time.Hour).Format(time.RFC3339), false},
		"no time":             {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCleanupEnv(t)
			c.add(t, tor{n: 1, queued: true, oldRow: true, queuedAt: tc.queuedAt})
			c.mustRun(t)
			if tc.removed {
				c.expectControls(t, "queue-delete:901")
			} else {
				c.expectControls(t)
			}
		})
	}
}

// Taking the id of a started queue entry moves the row's time to now, which
// would make the addon's own torrent look older than its row.
func TestOldQueuedRowIsJudgedBeforeItGetsItsID(t *testing.T) {
	for name, tc := range map[string]struct {
		before time.Duration // TorBox's time before the row's
		added  int64
	}{"the addon's": {10 * time.Second, 1}, "somebody else's": {time.Hour, 0}} {
		for how, learn := range map[string]func(c cenv) error{
			"cleanup": func(c cenv) error { _, _, err := c.store.runCleanup(context.Background()); return err },
			"play": func(c cenv) error {
				_, err := c.store.Ensure(context.Background(), hashN(1), sourceID, true)
				return err
			},
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				c := newCleanupEnv(t)
				c.add(t, tor{n: 1, noID: true, oldRow: true, createdAt: epoch.Add(-48*time.Hour - tc.before).Format(time.RFC3339)})
				if err := learn(c); err != nil {
					t.Fatal(err)
				}
				if r := c.row(t, hashN(1)); r.added != tc.added {
					t.Fatalf("row = %+v, want added %d", r, tc.added)
				}
			})
		}
	}
}

// A torrent that is not on the account proves nothing: the row waits, and a new
// upload makes it the addon's.
func TestOldRowOfAGoneTorrent(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, infoHash, 4, 1000, 2)
	if list, err := e.store.Stats(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("stats = %v, %v", list, err)
	}
	if r := e.row(t, infoHash); r.added != 2 {
		t.Fatalf("row = %+v", r)
	}
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err == nil {
		t.Fatal("want an error")
	}
	if r := e.row(t, infoHash); r.added != 2 || r.id != 4 {
		t.Fatalf("row after a refused upload = %+v", r)
	}
	e.tb.set(func(f *fakeTorbox) { f.createErr = "" })
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, infoHash); r.added != 1 {
		t.Fatalf("row after the upload = %+v", r)
	}
}

// Another copy than the row's is somebody else's, however young it is.
func TestOldRowOfAnotherCopyIsGivenUp(t *testing.T) {
	c := newCleanupEnv(t)
	c.add(t, tor{n: 1, oldRow: true, createdAt: epoch.Format(time.RFC3339)})
	c.done(1)
	c.mustExec(t, `UPDATE torbox_torrents SET torbox_id = 55`)
	c.mustRun(t)
	c.clk.advance(30 * 24 * time.Hour)
	c.mustRun(t)
	c.expectControls(t)
}

// Not known to be the addon's when the upload is refused as a duplicate.
func TestDuplicateAnswerForAnOldRowIsSomebodyElses(t *testing.T) {
	e := newEnv(t)
	e.insertRow(t, infoHash, 0, 1000, 2)
	e.tb.set(func(f *fakeTorbox) {
		f.appearOnCreate = &apiTorrent{ID: 11, Hash: infoHash, Name: movieName, Files: []apiFile{}}
	})
	if _, err := e.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, infoHash); r.id != 11 || r.added != 0 {
		t.Fatalf("row = %+v", r)
	}
}

// What was found for a row that changed meanwhile says nothing about it now.
func TestStaleOwnerIsNotStored(t *testing.T) {
	e := newEnv(t)
	const created = 1_700_000_000_000
	for name, tc := range map[string]struct {
		hash              string
		id, created, want int64
		added             int64
	}{
		"unchanged":       {hashN(1), 7, created, 1, 2},
		"added again":     {hashN(2), 7, created + 1, 2, 2},
		"another id":      {hashN(3), 8, created, 2, 2},
		"settled already": {hashN(4), 7, created, 0, 0},
	} {
		e.insertRow(t, tc.hash, tc.id, tc.created, tc.added)
		if err := e.store.settleOwner(context.Background(), tc.hash, 7, created, ours); err != nil {
			t.Fatal(err)
		}
		if got := e.row(t, tc.hash).added; got != tc.want {
			t.Errorf("%s: added_by_addon = %d, want %d", name, got, tc.want)
		}
	}
}

// The lookups missed the torrent, and TorBox answers the upload with the one it
// has: that one is still whose it was.
func TestAnUploadAnsweredWithTheOldIDKeepsTheOwner(t *testing.T) {
	for _, who := range []owner{foreign, ours, unsettled} {
		t.Run(fmt.Sprint(who), func(t *testing.T) {
			c := newCleanupEnv(t)
			c.ownReal(t, "tt1", false)
			c.mustExec(t, `UPDATE torbox_torrents SET added_by_addon = ?`, who)
			before := c.row(t, infoHash)
			c.tb.set(func(f *fakeTorbox) { f.torrents, f.nextID = map[int64]apiTorrent{}, 7 })
			if _, err := c.store.Ensure(context.Background(), infoHash, sourceID, true); err != nil {
				t.Fatal(err)
			}
			if got := c.row(t, infoHash); c.tb.uploadCount() != 1 || got != before {
				t.Fatalf("row = %+v, want %+v", got, before)
			}
		})
	}
}
