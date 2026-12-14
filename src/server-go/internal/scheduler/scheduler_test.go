package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/config"
)

func cfg(enabled bool, expr string) *config.Config {
	return &config.Config{DeleteAfterHitnrun: enabled, DeleteAfterHitnrunCron: expr}
}

func newCounting(t *testing.T) (*Scheduler, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	s := New(func(context.Context) { n.Add(1) })
	t.Cleanup(func() { <-s.Stop().Done() })
	return s, &n
}

func TestApplyEnabledRuns(t *testing.T) {
	s, n := newCounting(t)
	s.Apply(cfg(true, "0 3 * * *"))
	next := s.next()
	if next.IsZero() || next.Location() != time.Local || next.Hour() != 3 || next.Minute() != 0 {
		t.Fatalf("next run = %v, want 03:00 local", next)
	}
	s.runNow()
	if n.Load() != 1 {
		t.Errorf("job ran %d times, want 1", n.Load())
	}
}

func TestApplyDisabledStops(t *testing.T) {
	s, n := newCounting(t)
	s.Apply(cfg(true, "0 3 * * *"))
	s.Apply(cfg(false, "0 3 * * *"))
	if !s.next().IsZero() {
		t.Error("still scheduled after disabling")
	}
	s.runNow()
	if n.Load() != 0 {
		t.Error("job ran after disabling")
	}
}

func TestApplyNilKeepsSchedule(t *testing.T) {
	s, _ := newCounting(t)
	s.Apply(cfg(true, "0 3 * * *"))
	s.Apply(nil)
	if s.next().IsZero() {
		t.Error("nil config removed the schedule")
	}
}

func TestReapplyReplaces(t *testing.T) {
	s, _ := newCounting(t)
	s.Apply(cfg(true, "0 3 * * *"))
	s.Apply(cfg(true, "30 4 * * *"))
	if got := len(s.cron.Entries()); got != 1 {
		t.Fatalf("%d entries, want 1", got)
	}
	if next := s.next(); next.Hour() != 4 || next.Minute() != 30 {
		t.Errorf("next run = %v, want 04:30", next)
	}
}

func TestInvalidCronUnschedules(t *testing.T) {
	s, _ := newCounting(t)
	s.Apply(cfg(true, "0 3 * * *"))
	for _, bad := range []string{"@daily", "0 0 3 * * *", "nope", ""} {
		s.Apply(cfg(true, "0 3 * * *"))
		s.Apply(cfg(true, bad))
		if !s.next().IsZero() {
			t.Errorf("%q was scheduled", bad)
		}
	}
}

func TestNoOverlap(t *testing.T) {
	var n atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s := New(func(context.Context) {
		n.Add(1)
		started <- struct{}{}
		<-release
	})
	t.Cleanup(func() { <-s.Stop().Done() })
	s.Apply(cfg(true, "* * * * *"))

	done := make(chan struct{})
	go func() { s.runNow(); close(done) }()
	<-started
	s.runNow() // skipped: the first run is still going
	close(release)
	<-done
	if n.Load() != 1 {
		t.Errorf("job ran %d times, want 1", n.Load())
	}
	// A finished run does not block the next one.
	go func() { <-started }()
	s.runNow()
	if n.Load() != 2 {
		t.Errorf("job ran %d times after the first finished, want 2", n.Load())
	}
}

func TestStopCancelsJobContextAndWaits(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	s := New(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		close(finished)
	})
	s.Apply(cfg(true, "* * * * *"))
	go s.runNow()
	<-started
	select {
	case <-s.Stop().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
	select {
	case <-finished:
	default:
		t.Error("job context was not canceled")
	}
}
