package stream

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// slowTorbox answers from what it held when asked, after 200 ms and any extra
// time for the key, and notes every call.
type slowTorbox struct {
	mu       sync.Mutex
	has      map[string]bool
	finished map[string]bool
	err      error
	calls    []string
	extra    map[string]time.Duration // by key
}

func (s *slowTorbox) answer(call string, m map[string]bool) (map[string]bool, error) {
	key, _, _ := strings.Cut(call, " ")
	time.Sleep(200*time.Millisecond + s.extra[key])
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
	if s.err != nil {
		return nil, s.err
	}
	return m, nil
}

func (s *slowTorbox) CheckCached(_ context.Context, key string, hashes []string) (map[string]bool, error) {
	got := map[string]bool{}
	s.mu.Lock()
	for _, h := range hashes {
		if s.has[h] {
			got[h] = true
		}
	}
	s.mu.Unlock()
	return s.answer(key+" cached "+strings.Join(hashes, ","), got)
}

func (s *slowTorbox) FinishedHashes(_ context.Context, key string) (map[string]bool, error) {
	s.mu.Lock()
	m := s.finished
	s.mu.Unlock()
	return s.answer(key+" finished", m)
}

func (s *slowTorbox) set(has, finished map[string]bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.has, s.finished, s.err = has, finished, err
}

func (s *slowTorbox) takeCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calls
	s.calls = nil
	return c
}

func TestAvailability(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		yes := func(hs ...string) map[string]bool {
			m := map[string]bool{}
			for _, h := range hs {
				m[h] = true
			}
			return m
		}
		tb := &slowTorbox{has: yes("a"), finished: yes("f1")}
		a := NewAvailability(tb)
		// ask checks both answers, how long each took and TorBox's calls,
		// those of a background refresh included.
		ask := func(step, key, hashes string, wantCached, wantFinished map[string]bool, wantWait time.Duration, wantCalls ...string) {
			t.Helper()
			start := time.Now()
			c, err := a.CheckCached(t.Context(), key, strings.Split(hashes, ","))
			if err != nil || fmt.Sprint(c) != fmt.Sprint(wantCached) {
				t.Errorf("%s: cached = %v, %v, want %v", step, c, err, wantCached)
			}
			if d := time.Since(start); d != wantWait {
				t.Errorf("%s: cached took %v, want %v", step, d, wantWait)
			}
			f, err := a.FinishedHashes(t.Context(), key)
			if err != nil || fmt.Sprint(f) != fmt.Sprint(wantFinished) {
				t.Errorf("%s: finished = %v, %v, want %v", step, f, err, wantFinished)
			}
			time.Sleep(time.Second) // lets a refresh finish
			got := tb.takeCalls()
			slices.Sort(got)
			if !slices.Equal(got, wantCalls) {
				t.Errorf("%s: calls = %v, want %v", step, got, wantCalls)
			}
		}
		const wait = 200 * time.Millisecond

		ask("first", "k", "a,b", yes("a"), yes("f1"), wait, "k cached a,b", "k finished")
		tb.set(yes("b"), yes("f2"), nil)
		ask("fresh", "k", "A,b", yes("a"), yes("f1"), 0)
		ask("one new hash", "k", "a,c", yes("a"), yes("f1"), wait, "k cached c")

		time.Sleep(2 * time.Minute)
		ask("old answers, refreshed behind", "k", "a,b", yes("a"), yes("f1"), 0, "k cached a,b", "k finished")
		ask("refreshed", "k", "a,b", yes("b"), yes("f2"), 0)

		time.Sleep(2 * time.Minute)
		tb.set(yes("d"), yes("f2"), nil)
		ask("new and old hashes in one call", "k", "b,d", yes("d"), yes("f2"), wait, "k cached b,d", "k finished")

		time.Sleep(availabilityMax)
		tb.set(yes("a"), yes("f3"), nil)
		ask("too old", "k", "a,b", yes("a"), yes("f3"), wait, "k cached a,b", "k finished")

		// A failed refresh keeps the last answer until it is too old.
		time.Sleep(2 * time.Minute)
		tb.set(nil, nil, errors.New("down"))
		ask("failed refresh", "k", "a,b", yes("a"), yes("f3"), 0, "k cached a,b", "k finished")
		time.Sleep(availabilityMax)
		if _, err := a.CheckCached(t.Context(), "k", []string{"a"}); err == nil {
			t.Error("an expired answer was used when TorBox was down")
		}
		if _, err := a.FinishedHashes(t.Context(), "k"); err == nil {
			t.Error("an expired list was used when TorBox was down")
		}
		tb.takeCalls()

		tb.set(yes("a"), yes("f1"), nil)
		ask("after an error", "k", "a", yes("a"), yes("f1"), wait, "k cached a", "k finished")
		tb.set(yes(), yes(), nil)
		ask("another key", "k2", "a", yes(), yes(), wait, "k2 cached a", "k2 finished")
	})
}

// Several lists at once start one refresh, and a refresh for a key that is
// no longer used does not store its answer.
func TestAvailabilityRefreshesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The refresh for k is still running when k2 has its answer.
		tb := &slowTorbox{finished: map[string]bool{"old": true}, extra: map[string]time.Duration{"k": 300 * time.Millisecond}}
		a := NewAvailability(tb)
		if _, err := a.FinishedHashes(t.Context(), "k"); err != nil {
			t.Fatal(err)
		}
		tb.takeCalls()
		time.Sleep(2 * time.Minute)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() { _, _ = a.FinishedHashes(t.Context(), "k") })
		}
		wg.Wait()
		synctest.Wait() // the refresh has asked TorBox by now
		tb.set(nil, map[string]bool{"new": true}, nil)
		if got, _ := a.FinishedHashes(t.Context(), "k2"); !got["new"] {
			t.Errorf("k2 = %v", got)
		}
		time.Sleep(time.Second)
		if calls := tb.takeCalls(); len(calls) != 2 {
			t.Errorf("calls = %v, want one refresh and one for k2", calls)
		}
		if got, _ := a.FinishedHashes(t.Context(), "k2"); !got["new"] || got["old"] {
			t.Errorf("k2 after the old key's refresh = %v", got)
		}
	})
}

// A torrent somebody waits for shows as ready in the first list after TorBox
// has it, and until then the lists ask TorBox each time.
func TestAvailabilityOfAnUnfinishedTorrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tb := &slowTorbox{finished: map[string]bool{"old": true}}
		a := NewAvailability(tb)
		list := func(step string, want bool, wantCalls int) {
			t.Helper()
			got, err := a.FinishedHashes(t.Context(), "k")
			if err != nil || got["new"] != want {
				t.Errorf("%s: ready = %v, %v, want %v", step, got["new"], err, want)
			}
			time.Sleep(time.Second)
			if calls := tb.takeCalls(); len(calls) != wantCalls {
				t.Errorf("%s: calls = %v, want %d", step, calls, wantCalls)
			}
		}
		list("before the play", false, 1)
		a.Unfinished("NEW")
		list("downloading", false, 1)
		list("still downloading", false, 1)
		time.Sleep(5 * time.Minute)
		tb.set(nil, map[string]bool{"old": true, "new": true}, nil)
		list("downloaded", true, 1)
		list("remembered again", true, 0)

		// A torrent that never finishes is given up.
		a.Unfinished("stuck")
		list("stuck", true, 1)
		time.Sleep(unfinishedMax)
		list("the answer is too old", true, 1)
		list("given up", true, 0)
	})
}

// A refresh that asked before the torrent was finished ends after the list
// that found it finished.
func TestAvailabilityKeepsTheLaterAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tb := &slowTorbox{finished: map[string]bool{}, extra: map[string]time.Duration{}}
		a := NewAvailability(tb)
		_, _ = a.FinishedHashes(t.Context(), "k")
		time.Sleep(2 * time.Minute)
		tb.extra["k"] = time.Second
		_, _ = a.FinishedHashes(t.Context(), "k") // starts the slow refresh
		synctest.Wait()
		time.Sleep(100 * time.Millisecond)
		tb.extra = map[string]time.Duration{}
		tb.set(nil, map[string]bool{"new": true}, nil)
		a.Unfinished("new")
		if got, _ := a.FinishedHashes(t.Context(), "k"); !got["new"] {
			t.Fatal("the finished torrent is missing")
		}
		time.Sleep(5 * time.Second)
		if got, _ := a.FinishedHashes(t.Context(), "k"); !got["new"] {
			t.Error("the earlier question's answer replaced the later one")
		}
	})
}
