package stream

import (
	"context"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"
)

const (
	// availabilityFresh is how long a TorBox answer is used as it is.
	availabilityFresh = time.Minute
	// availabilityMax is how long an answer is still used while a refresh
	// runs in the background. Older ones are asked again first.
	availabilityMax = 10 * time.Minute
	// refreshTimeout bounds a background refresh.
	refreshTimeout = 30 * time.Second
)

// availability remembers for a short time what TorBox answered for the
// stream list, because each call takes TorBox about 200 ms. It only decides
// the "cached" mark and the order of streams: playback asks TorBox itself.
// Errors are not remembered. Only answers for the last used key are kept.
type availability struct {
	next TorboxLookup

	mu         sync.Mutex
	key        string
	cached     map[string]cachedAnswer // by lowercased hash
	finished   map[string]bool         // replaced, never changed
	finishedAt time.Time
	refreshing map[string]bool // running background refreshes, by name
}

type cachedAnswer struct {
	cached bool
	at     time.Time
}

func newAvailability(next TorboxLookup) *availability { return &availability{next: next} }

// useKey drops everything when the key changed. The caller holds mu.
func (a *availability) useKey(key string) {
	if a.cached == nil || a.key != key {
		a.key = key
		a.cached, a.refreshing = map[string]cachedAnswer{}, map[string]bool{}
		a.finished, a.finishedAt = nil, time.Time{}
	}
}

// CheckCached returns which of the hashes TorBox has cached. It waits for
// TorBox only when a hash has no usable answer.
func (a *availability) CheckCached(ctx context.Context, key string, hashes []string) (map[string]bool, error) {
	now := time.Now()
	known := map[string]bool{}
	var old []string // no answer, or no longer fresh
	wait := false
	a.mu.Lock()
	a.useKey(key)
	for _, h := range hashes {
		h = strings.ToLower(h)
		ans, ok := a.cached[h]
		age := now.Sub(ans.at)
		if !ok || age >= availabilityMax {
			wait = true
		} else if ans.cached {
			known[h] = true
		}
		if !ok || age >= availabilityFresh {
			old = append(old, h)
		}
	}
	a.mu.Unlock()

	if !wait {
		if len(old) > 0 {
			a.refresh(key, "checkcached", func(ctx context.Context) error {
				_, err := a.askCached(ctx, key, old)
				return err
			})
		}
		return known, nil
	}
	got, err := a.askCached(ctx, key, old)
	if err != nil {
		return nil, err
	}
	for _, h := range old {
		delete(known, h) // the new answer counts
	}
	maps.Copy(known, got)
	return known, nil
}

func (a *availability) askCached(ctx context.Context, key string, hashes []string) (map[string]bool, error) {
	got, err := a.next.CheckCached(ctx, key, hashes)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.key == key {
		maps.DeleteFunc(a.cached, func(_ string, ans cachedAnswer) bool { return now.Sub(ans.at) >= availabilityMax })
		for _, h := range hashes {
			a.cached[h] = cachedAnswer{got[h], now}
		}
	}
	return got, nil
}

// FinishedHashes returns the user's finished TorBox downloads.
func (a *availability) FinishedHashes(ctx context.Context, key string) (map[string]bool, error) {
	a.mu.Lock()
	a.useKey(key)
	finished, age := a.finished, time.Since(a.finishedAt)
	a.mu.Unlock()
	if finished == nil || age >= availabilityMax {
		return a.askFinished(ctx, key)
	}
	if age >= availabilityFresh {
		a.refresh(key, "mylist", func(ctx context.Context) error {
			_, err := a.askFinished(ctx, key)
			return err
		})
	}
	return finished, nil
}

func (a *availability) askFinished(ctx context.Context, key string) (map[string]bool, error) {
	got, err := a.next.FinishedHashes(ctx, key)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.key == key {
		a.finished, a.finishedAt = got, time.Now()
	}
	return got, nil
}

// refresh runs ask in the background, unless a refresh of that name is
// already running. It has its own context, so it outlives the request and
// its spans do not stretch the request's trace.
func (a *availability) refresh(key, name string, ask func(context.Context) error) {
	a.mu.Lock()
	running := a.refreshing
	if a.key != key || running[name] {
		a.mu.Unlock()
		return
	}
	running[name] = true
	a.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
		defer cancel()
		if err := ask(ctx); err != nil {
			slog.Warn("Failed to refresh TorBox availability", "error", err)
		}
		a.mu.Lock()
		delete(running, name)
		a.mu.Unlock()
	}()
}
