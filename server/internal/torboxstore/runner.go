package torboxstore

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
)

const (
	// cleanupInterval is how often the cleanup runs besides startup and a
	// queued play.
	cleanupInterval = time.Hour
	// queuedThrottle is the least time between two runs for the same queued
	// torrent: the player asks again and again while it waits.
	queuedThrottle = time.Minute
	// maxWanted bounds the clicks that are remembered until TorBox starts
	// their torrents.
	maxWanted = 100
	// clickGrace is how long a click is kept although its torrent is not in the
	// queue: TorBox's list can lag behind the upload.
	clickGrace = 5 * time.Minute
)

// runner runs a job on its own goroutine: once at start, on every interval and
// on every trigger. Triggers that arrive while the job runs add up to one more
// run, and two runs never overlap.
type runner struct {
	job      func(ctx context.Context)
	interval time.Duration

	wake chan struct{} // buffered: pending triggers coalesce here

	cancel context.CancelFunc
	done   chan struct{}
}

func newRunner(job func(ctx context.Context), interval time.Duration) *runner {
	return &runner{job: job, interval: interval, wake: make(chan struct{}, 1)}
}

// start begins the goroutine, with a first run at once. It ends with ctx or
// stop.
func (r *runner) start(ctx context.Context) {
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	r.trigger()
	go func() {
		defer close(r.done)
		ticker := time.NewTicker(r.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
			case <-ticker.C:
			}
			if ctx.Err() != nil {
				return
			}
			r.runOnce(ctx)
		}
	}()
}

func (r *runner) runOnce(ctx context.Context) {
	defer func() {
		// A panic must not end the cleanup for good.
		if p := recover(); p != nil {
			slog.ErrorContext(ctx, "TorBox cleanup panicked", "panic", p)
		}
	}()
	r.job(ctx)
}

// trigger asks for a run.
func (r *runner) trigger() {
	select {
	case r.wake <- struct{}{}:
	default: // one is pending already
	}
}

// stop cancels a running job and returns a channel that closes once the
// goroutine has ended.
func (r *runner) stop() <-chan struct{} {
	if r.cancel == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	r.cancel()
	return r.done
}

// Cleanup is the running background cleanup of a Store.
type Cleanup struct {
	s *Store
	r *runner

	mu   sync.Mutex
	last map[string]time.Time // hash -> last OnQueued that was let through
	// wanted holds the torrents a user asked for and found queued, with the
	// time of the last request, until TorBox started them. Only these entries
	// are ever started.
	wanted map[string]time.Time

	// fullAt is how many torrents were active when TorBox last refused to start
	// one for want of a free slot, 0 while unknown. Only job uses it.
	fullAt int
}

func newCleanup(s *Store) *Cleanup {
	c := &Cleanup{s: s, last: map[string]time.Time{}, wanted: map[string]time.Time{}}
	c.r = newRunner(c.job, cleanupInterval)
	return c
}

// StartCleanup starts the background cleanup: a run at startup, then every
// hour and after each play that finds its torrent queued. The runs use the
// settings stored at the time and clean up nothing unless the target is TorBox
// and delete after hit'n'run is on. Stop ends it.
func (s *Store) StartCleanup(ctx context.Context) *Cleanup {
	c := newCleanup(s)
	c.r.start(ctx)
	return c
}

// OnQueued tells the cleanup that a user asked, at the given time, to play the
// torrent infoHash, which waits in TorBox's queue. It returns at once. The
// player asks again and again, so a hash gets at most one run per minute.
func (c *Cleanup) OnQueued(infoHash string, requested time.Time) {
	now := c.s.nowFn()
	c.mu.Lock()
	defer c.mu.Unlock()
	if requested.After(c.wanted[infoHash]) {
		c.wanted[infoHash] = requested
	}
	if len(c.wanted) > maxWanted {
		clicks := c.clicksLocked()
		delete(c.wanted, clicks[len(clicks)-1].infoHash)
	}
	for h, at := range c.last {
		if now.Sub(at) >= queuedThrottle {
			delete(c.last, h)
		}
	}
	if _, throttled := c.last[infoHash]; throttled {
		return
	}
	c.last[infoHash] = now
	c.r.trigger()
}

// click is a torrent in Cleanup.wanted.
type click struct {
	infoHash string
	at       time.Time
}

// clicksLocked lists the wanted torrents, the newest request first.
func (c *Cleanup) clicksLocked() []click {
	out := make([]click, 0, len(c.wanted))
	for h, at := range c.wanted {
		out = append(out, click{h, at})
	}
	slices.SortFunc(out, func(a, b click) int {
		return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.infoHash, b.infoHash))
	})
	return out
}

// settle forgets a click, unless the torrent was requested again since.
func (c *Cleanup) settle(k click) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wanted[k.infoHash].Equal(k.at) {
		delete(c.wanted, k.infoHash)
	}
}

// Stop cancels the running cleanup. The returned context is done once the
// goroutine has ended; callers bound the wait themselves.
func (c *Cleanup) Stop() context.Context {
	stopped := c.r.stop()
	ctx, done := context.WithCancel(context.Background())
	go func() {
		<-stopped
		done()
	}()
	return ctx
}

// job is one run: the cleanup, then the start of the queue entries that users
// asked for, whatever became of the cleanup. The cleanup can take minutes, for
// its nCore lookups, so entries that fit in a free slot are started before it.
func (c *Cleanup) job(ctx context.Context) {
	early := c.startEarly(ctx)
	_, out, err := c.s.runCleanup(ctx)
	if ctx.Err() != nil {
		return
	}
	if len(out.deleted)+len(out.failed)+out.stopped > 0 {
		slog.InfoContext(ctx, "TorBox cleanup finished", "deleted", len(out.deleted), "stopped_seeding", out.stopped, "failed", len(out.failed), "slots_freed", out.freed)
	}
	if err != nil {
		slog.ErrorContext(ctx, "TorBox cleanup failed; nothing was changed unless logged above", "error", err)
	}
	if early.full && out.freed == 0 {
		return // refused a moment ago, and nothing has changed
	}
	if late := c.startWanted(ctx, early.sent); late.full {
		c.learnFull(ctx)
	}
}

// starts is what startWanted did.
type starts struct {
	// sent are the torrents TorBox was asked to start, except one that it
	// refused for want of a slot: that one was certainly not started.
	sent map[string]bool
	// full: TorBox refused because every slot is taken.
	full bool
}

// startEarly starts wanted queue entries when a slot is already free. TorBox
// does not say how many slots there are, so that is known only once a start was
// refused: a slot is free while fewer torrents are active than then. Unknown,
// or not to be found out now, means that the entries wait for the cleanup.
func (c *Cleanup) startEarly(ctx context.Context) starts {
	c.mu.Lock()
	n := len(c.wanted)
	c.mu.Unlock()
	if n == 0 || c.fullAt == 0 {
		return starts{}
	}
	active, err := c.activeTorrents(ctx)
	if err != nil || active >= c.fullAt {
		return starts{}
	}
	out := c.startWanted(ctx, nil)
	if out.full {
		c.fullAt = active + len(out.sent)
	}
	return out
}

// learnFull notes how many torrents are active now that the slots are full.
func (c *Cleanup) learnFull(ctx context.Context) {
	if n, err := c.activeTorrents(ctx); err == nil {
		c.fullAt = n
	}
}

// activeTorrents counts the torrents that hold a slot.
func (c *Cleanup) activeTorrents(ctx context.Context) (int, error) {
	set, err := c.s.settings(ctx)
	if err != nil {
		return 0, err
	}
	if !set.torbox {
		return 0, errors.New("the target is not TorBox")
	}
	all, err := c.s.Torbox.ListAll(ctx, set.key)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range all {
		if t.Active {
			n++
		}
	}
	return n, nil
}

// startWanted asks TorBox to start the queue entries that users clicked, the
// newest click first. TorBox does not say how many slots are free, so it is
// simply asked. A refused entry stays queued and is tried again on later runs,
// until it is started, gone from the queue for clickGrace, or was not requested
// for the period after which queue entries are removed. The torrents in skip
// are left out.
func (c *Cleanup) startWanted(ctx context.Context, skip map[string]bool) (out starts) {
	out.sent = map[string]bool{}
	c.mu.Lock()
	clicks := c.clicksLocked()
	c.mu.Unlock()
	if len(clicks) == 0 {
		return out
	}
	giveUp := func(err error) {
		slog.WarnContext(ctx, "Not starting queued TorBox torrents now", "error", err)
	}
	conf, err := c.s.Config.Get(ctx)
	if err != nil {
		giveUp(err)
		return out
	}
	if conf == nil || conf.DownloadTarget != config.TargetTorbox {
		return out
	}
	cfg := conf.TorboxCleanup
	if cfg.Validate() != nil {
		cfg = config.DefaultTorboxCleanup
	}
	now := c.s.nowFn()
	clicks = slices.DeleteFunc(clicks, func(k click) bool {
		expired := now.Sub(k.at) >= hours(cfg.QueueKeepHours)
		if expired {
			c.settle(k)
		}
		return expired
	})
	if len(clicks) == 0 {
		return out
	}
	key, err := c.s.APIKey(ctx)
	if err != nil {
		giveUp(err)
		return out
	}
	queued, err := c.s.Torbox.ListQueued(ctx, key)
	if err != nil {
		giveUp(err)
		return out
	}
	for _, k := range clicks {
		if ctx.Err() != nil {
			return out
		}
		if skip[k.infoHash] {
			continue
		}
		i := slices.IndexFunc(queued, func(q torbox.Queued) bool { return q.Hash == k.infoHash })
		if i < 0 {
			if now.Sub(k.at) >= clickGrace {
				c.settle(k) // started or removed meanwhile
			}
			continue
		}
		if err := c.s.Torbox.ControlQueued(ctx, key, queued[i].ID, torbox.QueueStart); err != nil {
			slog.InfoContext(ctx, "TorBox did not start the queued torrent; it stays queued", "name", queued[i].Name, "error", err)
			if torbox.IsActiveLimit(err) {
				out.full = true
				return out // the older clicks would be refused as well
			}
			out.sent[k.infoHash] = true // it may have been started all the same
			continue
		}
		slog.InfoContext(ctx, "Started the queued TorBox torrent", "name", queued[i].Name)
		out.sent[k.infoHash] = true
		c.settle(k)
	}
	return out
}
