package playback

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	adminToken  = "adminapitoken0000000000000000000"
	placeholder = localURL + "/torbox-downloading.mp4"
	cdnLink     = "https://cdn.torbox/x"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// allow is a request that ends at once.
func (g *clickGuard) allow(userID int64, imdbID, infoHash string) bool {
	clicked, leave := g.enter(userID, imdbID, infoHash)
	leave()
	return clicked
}

// --- the guard alone ---------------------------------------------------------

func newTestGuard() (*clickGuard, *fakeClock) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	g := newClickGuard()
	g.now = c.now
	return g, c
}

func TestClickGuardIdleLapse(t *testing.T) {
	g, c := newTestGuard()
	if !g.allow(1, "tt1", "a") || !g.allow(1, "tt1", "a") || g.allow(1, "tt1", "b") {
		t.Fatal("the first release must win")
	}
	c.advance(20*time.Second - 1)
	if g.allow(1, "tt1", "b") {
		t.Fatal("lapsed before 20 s")
	}
	// That blocked request restarted the 20 s.
	c.advance(20*time.Second - 1)
	if g.allow(1, "tt1", "b") {
		t.Fatal("a blocked request did not extend the claim")
	}
	c.advance(20 * time.Second)
	if !g.allow(1, "tt1", "b") {
		t.Fatal("still claimed after 20 s without a request")
	}
	if g.allow(1, "tt1", "a") {
		t.Fatal("the new claim does not hold")
	}
}

func TestClickGuardLapsesAfterFiveMinutes(t *testing.T) {
	g, c := newTestGuard()
	g.allow(1, "tt1", "a")
	for at := 10; at < 300; at += 10 {
		c.advance(10 * time.Second)
		if g.allow(1, "tt1", "b") {
			t.Fatalf("lapsed after %d s of requests", at)
		}
	}
	c.advance(10*time.Second - 1)
	if g.allow(1, "tt1", "b") {
		t.Fatal("lapsed before 5 minutes")
	}
	c.advance(1)
	if !g.allow(1, "tt1", "b") {
		t.Fatal("claimed for more than 5 minutes")
	}
}

// A request holds the title for as long as it runs, and 20 s from its end.
func TestClickGuardCountsFromTheEndOfARequest(t *testing.T) {
	for name, slow := range map[string]string{"the click": "a", "a blocked request": "b"} {
		t.Run(name, func(t *testing.T) {
			g, c := newTestGuard()
			g.allow(1, "tt1", "a")
			_, leave := g.enter(1, "tt1", slow)
			c.advance(time.Minute)
			_, leaveOther := g.enter(1, "tt1", "c") // while it runs
			leaveOther()
			c.advance(time.Minute)
			if g.allow(1, "tt1", "b") {
				t.Fatal("lapsed during a request")
			}
			c.advance(time.Minute)
			leave()
			c.advance(20*time.Second - 1)
			if g.allow(1, "tt1", "b") {
				t.Fatal("lapsed before 20 s after the end")
			}
			c.advance(20 * time.Second)
			if !g.allow(1, "tt1", "b") {
				t.Fatal("still claimed 20 s after the last request")
			}
		})
	}
}

func TestClickGuardLapsesAfterFiveMinutesDuringARequest(t *testing.T) {
	g, c := newTestGuard()
	_, leaveA := g.enter(1, "tt1", "a")
	c.advance(5*time.Minute - 1)
	if g.allow(1, "tt1", "b") {
		t.Fatal("lapsed before 5 minutes")
	}
	c.advance(1)
	if !g.allow(1, "tt1", "b") {
		t.Fatal("a hanging request holds the title for more than 5 minutes")
	}
	// Its end takes nothing from the release that has the title now.
	leaveA()
	if !g.allow(1, "tt1", "b") || g.allow(1, "tt1", "a") {
		t.Fatal("the old request took the title back")
	}
	// Nor does it make a lapsed claim live again.
	g, c = newTestGuard()
	_, leaveA = g.enter(1, "tt1", "a")
	c.advance(5 * time.Minute)
	leaveA()
	if !g.allow(1, "tt1", "b") {
		t.Fatal("claimed again by the end of a request")
	}
}

func TestClickGuardIndependentTitlesAndUsers(t *testing.T) {
	g, _ := newTestGuard()
	for _, k := range []struct {
		user int64
		imdb string
	}{{1, "tt1"}, {2, "tt1"}, {1, "tt2"}, {1, "tt3:1:1"}, {1, "tt3:1:2"}} {
		if !g.allow(k.user, k.imdb, fmt.Sprint(k)) {
			t.Errorf("%v is blocked by another user or title", k)
		}
	}
}

func TestClickGuardForgetsExpiredClaims(t *testing.T) {
	g, c := newTestGuard()
	for i := range 1000 {
		g.allow(1, "tt"+strconv.Itoa(i), "a")
	}
	c.advance(20 * time.Second)
	g.allow(1, "tt-new", "a")
	if n := len(g.claims); n != 1 {
		t.Fatalf("%d claims kept, want 1", n)
	}
}

func TestClickGuardConcurrent(t *testing.T) {
	g, _ := newTestGuard()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		allowed int
	)
	for i := range 50 {
		wg.Go(func() {
			if g.allow(1, "tt1", strconv.Itoa(i)) {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if allowed != 1 {
		t.Fatalf("%d releases claimed the title, want 1", allowed)
	}
}

// --- a player going down the list, with the real store and a fake TorBox -----

// release is one nCore torrent of a title; its id is the nCore id, and its
// .torrent is just that id.
type release int

func (r release) id() string   { return strconv.Itoa(int(r)) }
func (r release) hash() string { return fmt.Sprintf("%040x", int(r)) }

type releaseNcore struct{}

func (releaseNcore) TorrentURLByID(_ context.Context, id string) (string, error) { return id, nil }

func (releaseNcore) SeedRequiredInfoHashes(context.Context) ([]string, error) { return nil, nil }

func (releaseNcore) Download(_ context.Context, url string) ([]byte, *torrentfile.Details, error) {
	n, err := strconv.Atoi(url)
	if err != nil {
		return nil, nil, err
	}
	return []byte(url), &torrentfile.Details{InfoHash: release(n).hash(), Name: "Movie." + url}, nil
}

// account is a TorBox account with a number of slots and a queue.
type account struct {
	mu      sync.Mutex
	slots   int
	active  map[release]string // release → state; "uploading" is finished
	queue   []release
	uploads []release
	gate    chan struct{} // when set, createtorrent waits for it to close
	entered chan struct{} // receives when createtorrent is called
}

func (a *account) torrent(r release) map[string]any {
	state := a.active[r]
	return map[string]any{
		"id": int(r), "hash": strings.ToUpper(r.hash()), "name": "Movie." + r.id(), "download_state": state,
		"download_finished": state == "uploading", "progress": 0,
		"files": []any{map[string]any{"id": 3, "name": moviePath, "short_name": "The.Movie.2026.mkv", "size": 1024}},
	}
}

func (a *account) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data}) }
	fail := func(code, detail string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": code, "detail": detail})
	}
	if r.URL.Path == "/v1/api/torrents/createtorrent" {
		f, _, err := r.FormFile("file")
		if err != nil {
			fail("BAD_FORM", err.Error())
			return
		}
		b, _ := io.ReadAll(f)
		n, _ := strconv.Atoi(string(b))
		rel := release(n)
		a.mu.Lock()
		a.uploads = append(a.uploads, rel)
		gate := a.gate
		a.mu.Unlock()
		if gate != nil {
			a.entered <- struct{}{}
			<-gate
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, q := range a.queue {
			if q == rel {
				fail("DIFF_ISSUE", "Download already queued.")
				return
			}
		}
		if len(a.active) >= a.slots {
			a.queue = append(a.queue, rel)
			reply(map[string]any{"hash": rel.hash(), "queued_id": 1000 + n})
			return
		}
		a.active[rel] = "downloading"
		reply(map[string]any{"hash": rel.hash(), "torrent_id": n})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch r.URL.Path {
	case "/v1/api/torrents/mylist":
		if id := r.URL.Query().Get("id"); id != "" {
			n, _ := strconv.Atoi(id)
			if _, ok := a.active[release(n)]; !ok {
				fail("ITEM_NOT_FOUND", "")
				return
			}
			reply(a.torrent(release(n)))
			return
		}
		list := []any{}
		for rel := range a.active {
			list = append(list, a.torrent(rel))
		}
		reply(list)
	case "/v1/api/queued/getqueued":
		list := []any{}
		for _, rel := range a.queue {
			list = append(list, map[string]any{"id": 1000 + int(rel), "hash": rel.hash(), "name": "Movie." + rel.id()})
		}
		reply(list)
	case "/v1/api/torrents/requestdl":
		reply(cdnLink)
	default:
		http.NotFound(w, r)
	}
}

func (a *account) uploaded() []release {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]release{}, a.uploads...)
}

type hopRig struct {
	t        *testing.T
	db       *sql.DB
	r        chi.Router
	acc      *account
	src      *fakeSource
	clock    *fakeClock
	stopping context.CancelFunc
	finisher *Finisher
	// ensuring and ensured, when set, run before each Ensure and after each
	// successful one.
	ensuring, ensured   func()
	ensures, videoCalls atomic.Int32

	mu         sync.Mutex
	queued     []queuedCall
	unfinished []string // OnUnfinished calls
}

// spyStore is the real store; it counts the calls.
type spyStore struct {
	*torboxstore.Store
	g *hopRig
}

func (s spyStore) Ensure(ctx context.Context, infoHash, sourceID string, allowUpload bool) (torboxstore.Result, error) {
	s.g.ensures.Add(1)
	if s.g.ensuring != nil {
		s.g.ensuring()
	}
	res, err := s.Store.Ensure(ctx, infoHash, sourceID, allowUpload)
	if err == nil && s.g.ensured != nil {
		s.g.ensured()
	}
	return res, err
}

func (s spyStore) SetLastVideo(ctx context.Context, infoHash, videoID string) error {
	s.g.videoCalls.Add(1)
	return s.Store.SetLastVideo(ctx, infoHash, videoID)
}

type queuedCall struct {
	infoHash  string
	requested time.Time
}

// queuedCalls are the info hashes OnQueued was called with.
func (g *hopRig) queuedCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []string{}
	for _, q := range g.queued {
		out = append(out, q.infoHash)
	}
	return out
}

// finished waits for the canceled plays to be finished.
func (g *hopRig) finished() { g.finisher.running.Wait() }

func (g *hopRig) lastVideo(r release) string {
	g.t.Helper()
	var v sql.NullString
	if err := g.db.QueryRow(`SELECT last_video_id FROM torbox_torrents WHERE info_hash = ?`, r.hash()).Scan(&v); err != nil {
		g.t.Fatal(err)
	}
	return v.String
}

func newHopRig(t *testing.T, slots int, active map[release]string) *hopRig {
	t.Helper()
	d := dbtest.Fixture(t)
	if _, err := d.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, torboxKey); err != nil {
		t.Fatal(err)
	}
	if active == nil {
		active = map[release]string{}
	}
	g := &hopRig{t: t, db: d, r: chi.NewRouter(), src: &fakeSource{err: errors.New("GetOrAdd must not be called in TorBox mode")},
		acc:   &account{slots: slots, active: active, entered: make(chan struct{}, 10)},
		clock: &fakeClock{t: time.Unix(1_800_000_000, 0)}, finisher: NewFinisher()}
	stopping, stop := context.WithCancel(context.Background())
	g.stopping = stop
	t.Cleanup(func() { stop(); <-g.finisher.Stop().Done() })
	srv := httptest.NewServer(g.acc)
	t.Cleanup(srv.Close)
	users := &user.Store{DB: d}
	cfg := &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	client := &torbox.Client{BaseURL: srv.URL}
	p := newPlayer(PlayDeps{
		Auth:         &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Config:       cfg,
		Torrents:     g.src,
		Torbox:       spyStore{&torboxstore.Store{DB: d, Torbox: client, Config: cfg, Ncore: releaseNcore{}}, g},
		TorboxClient: client,
		Finisher:     g.finisher,
		Stopping:     stopping,
		OnQueued: func(infoHash string, requested time.Time) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.queued = append(g.queued, queuedCall{infoHash, requested})
		},
		OnUnfinished: func(infoHash string) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.unfinished = append(g.unfinished, infoHash)
		},
	})
	p.guard.now = g.clock.now
	g.r.Route("/api", p.routes)
	return g
}

// play requests one release of a title and returns where it was sent.
func (g *hopRig) play(ctx context.Context, token, imdbID string, rel release) (int, string) {
	w := httptest.NewRecorder()
	target := streamURL(token, func(q url.Values) {
		q.Set("imdbId", imdbID)
		q.Set("torrentSourceId", rel.id())
		q.Set("infoHash", strings.ToUpper(rel.hash()))
	})
	g.r.ServeHTTP(w, httptest.NewRequest("GET", target, nil).WithContext(ctx))
	return w.Code, w.Header().Get("Location")
}

func (g *hopRig) wantPlay(token, imdbID string, rel release, location string) {
	g.t.Helper()
	if code, loc := g.play(context.Background(), token, imdbID, rel); code != 302 || loc != location {
		g.t.Errorf("release %d of %s: got %d %q, want a redirect to %q", rel, imdbID, code, loc, location)
	}
}

func (g *hopRig) wantUploads(want ...release) {
	g.t.Helper()
	if got := g.acc.uploaded(); fmt.Sprint(got) != fmt.Sprint(want) {
		g.t.Errorf("uploads = %v, want %v", got, want)
	}
}

// 2026-12-30: with all slots taken, one click put all 6 releases of a film
// into the TorBox queue, twice.
func TestHopWithFullSlotsUploadsOnce(t *testing.T) {
	g := newHopRig(t, 1, map[release]string{99: "uploading"})
	for range 2 {
		for rel := release(1); rel <= 6; rel++ {
			g.wantPlay(aliceToken, "tt1", rel, placeholder)
			g.clock.advance(1500 * time.Millisecond)
		}
	}
	g.wantUploads(1)
	// Only the clicked release counts as watched, and gets a slot made for it.
	if want := "2/" + release(1).hash(); len(g.src.views) != 2 || g.src.views[0] != want || g.src.views[1] != want {
		t.Errorf("views = %v", g.src.views)
	}
	if want := release(1).hash(); !slices.Equal(g.queuedCalls(), []string{want, want}) {
		t.Errorf("OnQueued calls = %v", g.queuedCalls())
	}
}

// A long list, at the paces seen on 2026-12-30 and 2026-12-28.
func TestHopDownALongListUploadsOnce(t *testing.T) {
	for _, tc := range []struct {
		releases release
		every    time.Duration
	}{{50, 1500 * time.Millisecond}, {20, 10 * time.Second}} {
		g := newHopRig(t, 1, map[release]string{99: "uploading"})
		for rel := release(1); rel <= tc.releases; rel++ {
			g.wantPlay(aliceToken, "tt1", rel, placeholder)
			g.clock.advance(tc.every)
		}
		g.wantUploads(1)
	}
}

// The player asks for every release at once.
func TestConcurrentHopUploadsOnce(t *testing.T) {
	g := newHopRig(t, 5, nil)
	var wg sync.WaitGroup
	for rel := release(1); rel <= 6; rel++ {
		wg.Go(func() { g.wantPlay(aliceToken, "tt1", rel, placeholder) })
	}
	wg.Wait()
	if n := len(g.acc.uploaded()); n != 1 {
		t.Errorf("%d uploads, want 1", n)
	}
}

func TestHopAfterSlowCancelledRequestUploadsOnce(t *testing.T) {
	g := newHopRig(t, 1, map[release]string{99: "uploading"})
	g.acc.gate = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.play(ctx, aliceToken, "tt1", 1)
	}()
	<-g.acc.entered
	g.clock.advance(10 * time.Second)
	cancel()
	<-done
	for rel := release(2); rel <= 6; rel++ {
		g.wantPlay(aliceToken, "tt1", rel, placeholder)
		g.clock.advance(1500 * time.Millisecond)
	}
	close(g.acc.gate)
	g.wantPlay(aliceToken, "tt1", 1, placeholder)
	g.wantUploads(1)
}

// Every request waits longer for nCore and TorBox than a claim lasts.
func TestHopAfterASlowAnswerUploadsOnce(t *testing.T) {
	g := newHopRig(t, 1, map[release]string{99: "uploading"})
	for rel := release(1); rel <= 6; rel++ {
		gate := make(chan struct{})
		g.acc.mu.Lock()
		g.acc.gate = gate
		g.acc.mu.Unlock()
		done := make(chan struct{})
		go func() { defer close(done); g.play(context.Background(), aliceToken, "tt1", rel) }()
		select {
		case <-g.acc.entered:
			g.clock.advance(21 * time.Second)
		case <-done:
		}
		close(gate)
		<-done
		g.clock.advance(1500 * time.Millisecond)
	}
	g.wantUploads(1)
}

// cancelDuringUpload clicks release 1, and cancels the request while TorBox
// still works on the upload. The upload ends once release is called.
func (g *hopRig) cancelDuringUpload() (release func()) {
	g.t.Helper()
	gate := make(chan struct{})
	g.acc.mu.Lock()
	g.acc.gate = gate
	g.acc.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.play(ctx, aliceToken, "tt1", 1) }()
	<-g.acc.entered
	cancel()
	<-done
	return sync.OnceFunc(func() { close(gate) })
}

// The player gives up before TorBox has answered "queued", and never asks for
// this release again.
func TestCanceledClickIsFinished(t *testing.T) {
	t.Run("queued", func(t *testing.T) {
		g := newHopRig(t, 1, map[release]string{99: "uploading"})
		clicked := time.Now()
		release1 := g.cancelDuringUpload()
		answered := time.Now()
		for rel := release(2); rel <= 6; rel++ {
			g.wantPlay(aliceToken, "tt1", rel, placeholder)
			g.clock.advance(1500 * time.Millisecond)
		}
		if got := g.queuedCalls(); len(got) != 0 {
			t.Errorf("told before TorBox answered: %v", got)
		}
		release1()
		g.finished()
		g.wantUploads(1)
		if got := g.queuedCalls(); !slices.Equal(got, []string{release(1).hash()}) {
			t.Errorf("OnQueued calls = %v, want release 1 once", got)
		} else if at := g.queued[0].requested; at.Before(clicked) || at.After(answered) {
			t.Errorf("requested at %v, want the time of the click", at)
		}
		if got := g.lastVideo(1); got != "tt1" {
			t.Errorf("last video = %q", got)
		}
		if len(g.src.views) != 1 { // the click's own
			t.Errorf("views = %v", g.src.views)
		}
	})
	t.Run("started", func(t *testing.T) {
		g := newHopRig(t, 5, nil)
		g.cancelDuringUpload()()
		g.finished()
		g.wantUploads(1)
		if got := g.queuedCalls(); len(got) != 0 {
			t.Errorf("OnQueued calls = %v", got)
		}
		if got := g.lastVideo(1); got != "tt1" {
			t.Errorf("last video = %q", got)
		}
	})
	// Canceled before TorBox was even asked: the release holds the title, so it
	// is the one that must be uploaded.
	t.Run("at once", func(t *testing.T) {
		g := newHopRig(t, 1, map[release]string{99: "uploading"})
		ctx, cancel := context.WithCancel(context.Background())
		g.src.onView = func(ctx context.Context) error { cancel(); <-ctx.Done(); return ctx.Err() }
		g.play(ctx, aliceToken, "tt1", 1)
		g.finished()
		g.wantUploads(1)
		if got := g.queuedCalls(); !slices.Equal(got, []string{release(1).hash()}) {
			t.Errorf("OnQueued calls = %v", got)
		}
	})
}

// Canceled just after TorBox answered: the handler finishes the click itself.
func TestClickCanceledAfterTheAnswerIsNotedOnce(t *testing.T) {
	g := newHopRig(t, 1, map[release]string{99: "uploading"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.ensured = cancel
	g.play(ctx, aliceToken, "tt1", 1)
	g.finished()
	if got := g.queuedCalls(); !slices.Equal(got, []string{release(1).hash()}) {
		t.Errorf("OnQueued calls = %v, want one", got)
	}
	if n := g.videoCalls.Load(); n != 1 {
		t.Errorf("%d SetLastVideo calls, want 1", n)
	}
	if got := g.lastVideo(1); got != "tt1" {
		t.Errorf("last video = %q", got)
	}
}

// Nothing is finished for a release that the player merely passed by, for a
// play that failed, or during a shutdown.
func TestOnlyCanceledClicksAreFinished(t *testing.T) {
	t.Run("blocked release", func(t *testing.T) {
		g := newHopRig(t, 1, map[release]string{99: "uploading"})
		g.wantPlay(aliceToken, "tt1", 1, placeholder)
		ctx, cancel := context.WithCancel(context.Background())
		g.ensuring = cancel
		g.play(ctx, aliceToken, "tt1", 2)
		g.finished()
		g.wantUploads(1)
		if n := g.ensures.Load(); n != 2 {
			t.Errorf("%d Ensure calls, want the 2 of the requests", n)
		}
	})
	t.Run("failed play", func(t *testing.T) {
		g := newHopRig(t, 1, nil)
		g.src.viewErr = errors.New("disk full")
		g.play(context.Background(), aliceToken, "tt1", 1)
		g.finished()
		g.wantUploads()
	})
	t.Run("shutdown", func(t *testing.T) {
		g := newHopRig(t, 1, map[release]string{99: "uploading"})
		g.src.onView = func(ctx context.Context) error { g.stopping(); <-ctx.Done(); return ctx.Err() }
		g.play(context.Background(), aliceToken, "tt1", 1)
		g.finished()
		g.wantUploads()
	})
}

// A shutdown must not wait for TorBox, and the database closes after it.
func TestStopEndsTheFinishingOfACanceledClick(t *testing.T) {
	g := newHopRig(t, 1, map[release]string{99: "uploading"})
	release1 := g.cancelDuringUpload()
	defer release1()
	select {
	case <-g.finisher.Stop().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("still running after Stop")
	}
	if got := g.queuedCalls(); len(got) != 0 {
		t.Errorf("OnQueued calls = %v", got)
	}
}

func TestFinisher(t *testing.T) {
	type key struct{}
	f := NewFinisher()
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "v"))
	cancel()
	started, ended := make(chan struct{}), false
	f.run(ctx, func(ctx context.Context) {
		if ctx.Err() != nil || ctx.Value(key{}) != "v" {
			t.Errorf("job context: err %v, value %v", ctx.Err(), ctx.Value(key{}))
		}
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > finishTimeout {
			t.Errorf("deadline = %v, %v", d, ok)
		}
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		ended = true
	})
	f.run(ctx, func(context.Context) { panic("boom") }) // must not end the process
	<-started
	<-f.Stop().Done()
	if !ended {
		t.Error("Stop did not wait for the job")
	}
	f.run(ctx, func(context.Context) { t.Error("a job after Stop") })
	<-f.Stop().Done()
}

func TestFinisherStopRacesWithRun(t *testing.T) {
	f := NewFinisher()
	var (
		wg      sync.WaitGroup
		running atomic.Int32
	)
	for range 50 {
		wg.Go(func() {
			f.run(context.Background(), func(context.Context) { running.Add(1); defer running.Add(-1); time.Sleep(time.Millisecond) })
		})
	}
	<-f.Stop().Done()
	if n := running.Load(); n != 0 {
		t.Errorf("%d jobs run after Stop", n)
	}
	wg.Wait()
	if n := running.Load(); n != 0 {
		t.Errorf("%d jobs began after Stop", n)
	}
}

func TestHopFromADownloadingReleaseUploadsNothing(t *testing.T) {
	g := newHopRig(t, 5, map[release]string{1: "downloading"})
	// Added by the addon earlier, so that the click itself uploads nothing.
	if _, err := g.db.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id) VALUES (?, 1)`, release(1).hash()); err != nil {
		t.Fatal(err)
	}
	for rel := release(1); rel <= 6; rel++ {
		g.wantPlay(aliceToken, "tt1", rel, placeholder)
		g.clock.advance(1500 * time.Millisecond)
	}
	g.wantUploads()
	if got := g.queuedCalls(); len(got) != 0 {
		t.Errorf("OnQueued calls = %v", got)
	}
}

func TestHopFromAFailedReleaseUploadsNothing(t *testing.T) {
	g := newHopRig(t, 5, nil)
	g.wantPlay(aliceToken, "tt1", 1, placeholder)
	g.acc.mu.Lock()
	g.acc.active[1] = "failed (no seeds)"
	g.acc.mu.Unlock()
	if code, _ := g.play(context.Background(), aliceToken, "tt1", 1); code != 502 {
		t.Errorf("failed release: got %d, want 502", code)
	}
	for rel := release(2); rel <= 6; rel++ {
		g.wantPlay(aliceToken, "tt1", rel, placeholder)
	}
	g.wantUploads(1)
}

func TestUsersAndEpisodesAreIndependent(t *testing.T) {
	g := newHopRig(t, 10, nil)
	g.wantPlay(aliceToken, "tt1", 1, placeholder)
	g.wantPlay(adminToken, "tt1", 2, placeholder)
	g.wantPlay(aliceToken, "tt2:1:1", 3, placeholder)
	g.wantPlay(aliceToken, "tt2:1:2", 4, placeholder)
	g.wantUploads(1, 2, 3, 4)
	// ".json" is not part of the title.
	g.wantPlay(aliceToken, "tt2:1:2.json", 5, placeholder)
	g.wantUploads(1, 2, 3, 4)
}

func TestAnotherReleaseUploadsOnceTheClaimLapsed(t *testing.T) {
	g := newHopRig(t, 10, nil)
	g.wantPlay(aliceToken, "tt1", 1, placeholder)
	g.wantPlay(aliceToken, "tt1", 2, placeholder)
	g.wantUploads(1)
	g.clock.advance(20 * time.Second)
	g.wantPlay(aliceToken, "tt1", 2, placeholder)
	g.wantUploads(1, 2)
}

func TestBlockedReleaseOnTheAccountPlays(t *testing.T) {
	g := newHopRig(t, 5, map[release]string{2: "uploading", 3: "downloading"})
	g.wantPlay(aliceToken, "tt1", 1, placeholder)
	g.wantPlay(aliceToken, "tt1", 2, cdnLink)
	g.wantPlay(aliceToken, "tt1", 3, placeholder)
	g.wantPlay(aliceToken, "tt1", 4, placeholder)
	g.wantUploads(1)
	// The view keeps the cleanup away from a film that is playing.
	want := fmt.Sprintf("[2/%s 2/%s 2/%s]", release(1).hash(), release(2).hash(), release(3).hash())
	if got := fmt.Sprint(g.src.views); got != want {
		t.Errorf("views = %v, want %v", got, want)
	}
}

// Hopping over an entry that waits in the queue is not a click on it: it must
// neither be started nor look recently wanted.
func TestBlockedQueuedReleaseIsNotStarted(t *testing.T) {
	g := newHopRig(t, 1, map[release]string{99: "uploading"})
	g.acc.queue = []release{2}
	g.wantPlay(aliceToken, "tt1", 1, placeholder)
	g.wantPlay(aliceToken, "tt1", 2, placeholder)
	if got := g.queuedCalls(); !slices.Equal(got, []string{release(1).hash()}) || len(g.src.views) != 1 {
		t.Errorf("OnQueued calls = %v, views = %v; want release 1 only", got, g.src.views)
	}
}

// Only the click stores what is being watched: a release the player merely
// passed by must not look like the video of a torrent, or the cleanup would
// treat a film as a series.
func TestOnlyTheClickedReleaseStoresTheLastVideo(t *testing.T) {
	g := newHopRig(t, 5, map[release]string{2: "uploading"})
	g.wantPlay(aliceToken, "tt1:2:3", 1, placeholder)
	g.wantPlay(aliceToken, "tt1:2:3", 2, cdnLink) // blocked, but on the account
	g.wantPlay(aliceToken, "tt1:2:3", 4, placeholder)
	last := func(r release) (v sql.NullString, found bool) {
		err := g.db.QueryRow(`SELECT last_video_id FROM torbox_torrents WHERE info_hash = ?`, r.hash()).Scan(&v)
		return v, err == nil
	}
	if v, ok := last(1); !ok || v.String != "tt1:2:3" {
		t.Errorf("clicked release: %+v, %v", v, ok)
	}
	if v, ok := last(2); ok && v.Valid {
		t.Errorf("blocked release stored %q", v.String)
	}
	if v, ok := last(4); ok && v.Valid {
		t.Errorf("blocked release stored %q", v.String)
	}
}

// The stream list must hear of every torrent somebody waits for, and of none
// that is ready.
func TestUnfinishedTorrentsAreReported(t *testing.T) {
	reported := func(g *hopRig) string {
		g.mu.Lock()
		defer g.mu.Unlock()
		slices.Sort(g.unfinished)
		return strings.Join(slices.Compact(g.unfinished), ",")
	}
	for _, c := range []struct {
		name   string
		slots  int
		active map[release]string
		play   func(g *hopRig)
		want   string
	}{
		{"queued", 1, map[release]string{99: "uploading"}, func(g *hopRig) { g.wantPlay(aliceToken, "tt1", 1, placeholder) }, release(1).hash()},
		{"started", 5, nil, func(g *hopRig) { g.wantPlay(aliceToken, "tt1", 1, placeholder) }, release(1).hash()},
		{"canceled", 5, nil, func(g *hopRig) { g.cancelDuringUpload()(); g.finished() }, release(1).hash()},
		{"downloading, not the click", 1, map[release]string{2: "downloading"}, func(g *hopRig) {
			g.wantPlay(aliceToken, "tt1", 1, placeholder)
			g.mu.Lock()
			g.unfinished = nil
			g.mu.Unlock()
			g.wantPlay(aliceToken, "tt1", 2, placeholder)
		}, release(2).hash()},
		{"ready", 5, map[release]string{1: "uploading"}, func(g *hopRig) { g.wantPlay(aliceToken, "tt1", 1, cdnLink) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newHopRig(t, c.slots, c.active)
			c.play(g)
			if got := reported(g); got != c.want {
				t.Errorf("reported %q, want %q", got, c.want)
			}
		})
	}
}
