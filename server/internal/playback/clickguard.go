package playback

import (
	"sync"
	"time"
)

const (
	// claimIdle is how long a claim outlives the last request for its title,
	// counted from the end of that request: it can wait long for an upload.
	// Players go down the list 1 to 2 seconds apart.
	claimIdle = 20 * time.Second
	// claimMax ends a claim however many requests keep extending it. It is long
	// enough for a player that goes down a long list 10 seconds apart.
	claimMax = 5 * time.Minute
)

// clickGuard lets only the first requested release of a title upload to
// TorBox. A player that gets no video soon enough requests the next releases
// of the list by itself, which would fill the TorBox queue from one click.
type clickGuard struct {
	now func() time.Time

	mu     sync.Mutex
	claims map[claimKey]*claim
}

// claimKey is one title of one user. The IMDb id includes the season and
// episode.
type claimKey struct {
	userID int64
	imdbID string
}

type claim struct {
	infoHash        string
	madeAt, expires time.Time
	// open counts the running requests for the title. The claim lasts while
	// there are any, within claimMax.
	open int
}

// touch extends the claim: claimIdle from now, but claimMax after it was made
// at most.
func (c *claim) touch(now time.Time) {
	c.expires = now.Add(claimIdle)
	if end := c.madeAt.Add(claimMax); c.expires.After(end) {
		c.expires = end
	}
}

func (c *claim) lapsed(now time.Time) bool {
	if c.open > 0 {
		return !now.Before(c.madeAt.Add(claimMax))
	}
	return !now.Before(c.expires)
}

func newClickGuard() *clickGuard {
	return &clickGuard{now: time.Now, claims: map[claimKey]*claim{}}
}

// enter reports whether this play request may upload infoHash: it holds the
// claim on the title, or gets it because nobody does. Every request, also a
// refused one, extends the claim, both when it starts and when it ends: the
// caller calls leave once when the request is over.
func (g *clickGuard) enter(userID int64, imdbID, infoHash string) (clicked bool, leave func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	// Few claims are live at a time, so a sweep per request is cheap and
	// needs no background goroutine.
	for k, c := range g.claims {
		if c.lapsed(now) {
			delete(g.claims, k)
		}
	}
	k := claimKey{userID, imdbID}
	c, ok := g.claims[k]
	if !ok {
		c = &claim{infoHash: infoHash, madeAt: now}
		g.claims[k] = c
	}
	c.open++
	c.touch(now)
	return c.infoHash == infoHash, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		// Without effect on a later claim of another release: c is not that one.
		c.open--
		c.touch(g.now())
	}
}
