// Package scheduler runs the hit-and-run cleanup job on the cron schedule
// from the configuration.
package scheduler

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/config"
)

// Scheduler owns at most one scheduled cleanup entry.
type Scheduler struct {
	job    func(context.Context)
	cron   *cron.Cron
	ctx    context.Context
	cancel context.CancelFunc

	running atomic.Bool
	wg      sync.WaitGroup

	mu    sync.Mutex
	id    cron.EntryID
	armed bool
}

// New returns a started scheduler with nothing scheduled. job receives a
// context that Stop cancels.
func New(job func(context.Context)) *Scheduler {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Scheduler{
		job: job, ctx: ctx, cancel: cancel,
		cron: cron.New(cron.WithParser(config.CronParser), cron.WithLocation(time.Local)),
	}
	s.cron.Start()
	return s
}

// Apply schedules, reschedules or removes the job to match c. A nil config
// changes nothing. An expression the config validator rejects is logged and
// leaves nothing scheduled.
func (s *Scheduler) Apply(c *config.Config) {
	if c == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.armed {
		s.cron.Remove(s.id)
		s.armed = false
	}
	if !c.DeleteAfterHitnrun {
		return
	}
	expr := c.DeleteAfterHitnrunCron
	if !config.ValidCron(expr) {
		slog.Error("Invalid hit-and-run cleanup cron expression, not scheduling", "cron", expr)
		return
	}
	id, err := s.cron.AddFunc(expr, s.run)
	if err != nil {
		slog.Error("Failed to schedule hit-and-run cleanup", "cron", expr, "error", err)
		return
	}
	s.id, s.armed = id, true
	slog.Info("Scheduled hit-and-run cleanup", "cron", expr)
}

// run executes the job unless a previous run is still going.
func (s *Scheduler) run() {
	if !s.running.CompareAndSwap(false, true) {
		slog.Warn("Skipping hit-and-run cleanup: the previous run is still going")
		return
	}
	s.wg.Add(1)
	defer func() {
		s.running.Store(false)
		s.wg.Done()
	}()
	s.job(s.ctx)
}

// Stop cancels the job context and stops scheduling. The returned context is
// done once any running job has returned; callers bound the wait themselves.
func (s *Scheduler) Stop() context.Context {
	s.cancel()
	stopped := s.cron.Stop()
	ctx, done := context.WithCancel(context.Background())
	go func() {
		<-stopped.Done()
		s.wg.Wait()
		done()
	}()
	return ctx
}

// next is the next scheduled run, or the zero time when nothing is scheduled.
func (s *Scheduler) next() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.armed {
		return time.Time{}
	}
	return s.cron.Entry(s.id).Next
}

// runNow runs the scheduled job as the cron would, or does nothing when
// nothing is scheduled. It is the test seam for waiting a real minute.
func (s *Scheduler) runNow() {
	s.mu.Lock()
	armed, id := s.armed, s.id
	s.mu.Unlock()
	if armed {
		s.cron.Entry(id).Job.Run()
	}
}
