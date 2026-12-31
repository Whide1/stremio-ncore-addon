package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// shutdownTimeout bounds the whole graceful shutdown. docker stop sends
// SIGKILL 10 s after SIGTERM by default, so this leaves 2 s to spare.
const shutdownTimeout = 8 * time.Second

// Each step of the shutdown ends by its own fraction of the budget, counted
// from the start, so a step that runs out of time does not take the time of
// the steps after it: the servers drain until 7/16 (then their connections
// are force-closed), the scheduler job, the TorBox cleanup, the canceled plays
// being finished and the startup work are awaited until 9/16, the engine closes
// until 13/16, the database until 14/16 and the telemetry flush, which has 2 s
// of its own, until the end.
const (
	serversShare = 7 // of 16
	waitShare    = 9
	engineShare  = 13
	dbShare      = 14
)

// server is the part of *http.Server the shutdown uses.
type server interface {
	Shutdown(context.Context) error
	Close() error
}

// lifecycle is what a graceful shutdown stops, in order.
type lifecycle struct {
	stopStreams      func()                 // cancels the stopping context: streams and pending adds end
	cancelBackground func()                 // stops startup background work (LoadExisting)
	stopScheduler    func() context.Context // done once a running job has returned
	stopCleanup      func() context.Context // the TorBox cleanup; done once a run has returned; nil skips it
	stopFinisher     func() context.Context // finishing canceled plays; done once that has ended; nil skips it
	servers          []server               // HTTP and HTTPS
	background       <-chan struct{}        // closed once background work has returned
	closeEngine      func() error           // flushes bitfields to the database
	closeDB          func() error
	flushTelemetry   func() error // exports what is still buffered; nil skips it
}

// shutdown stops everything in order within budget: streams, background work
// and the scheduler first (so in-flight streams and a running job end
// early), then the servers, then it waits for the job and background work
// before closing the engine and the database. Every step runs even when an
// earlier one ran out of its time. Step failures, and servers that had to be
// force-closed, are logged and returned joined.
func (l *lifecycle) shutdown(budget time.Duration) error {
	start := time.Now()
	by := func(share int) time.Time { return start.Add(budget * time.Duration(share) / 16) }
	var errs []error
	fail := func(msg string, err error) {
		slog.Error(msg, "error", err)
		errs = append(errs, fmt.Errorf("%s: %w", msg, err))
	}

	if l.stopStreams != nil {
		l.stopStreams()
	}
	l.cancelBackground()
	slog.Debug("Stopping scheduled background work...")
	schedStopped := l.stopScheduler()
	var cleanupStopped context.Context
	if l.stopCleanup != nil {
		cleanupStopped = l.stopCleanup()
	}
	var finisherStopped context.Context
	if l.stopFinisher != nil {
		finisherStopped = l.stopFinisher()
	}

	if err := l.shutdownServers(by(serversShare)); err != nil {
		fail("Failed to close server listener", err)
	}

	if err := waitUntil(schedStopped.Done(), by(waitShare)); err != nil {
		fail("Failed to stop scheduled background work", err)
	} else {
		slog.Debug("Scheduled background work stopped.")
	}
	if cleanupStopped != nil {
		if err := waitUntil(cleanupStopped.Done(), by(waitShare)); err != nil {
			fail("Failed to stop the TorBox cleanup", err)
		}
	}
	if finisherStopped != nil {
		if err := waitUntil(finisherStopped.Done(), by(waitShare)); err != nil {
			fail("Failed to stop finishing canceled TorBox plays", err)
		}
	}
	if err := waitUntil(l.background, by(waitShare)); err != nil {
		fail("Failed to stop loading existing torrents", err)
	}

	slog.Debug("Stopping torrent client...")
	if err := runUntil(l.closeEngine, by(engineShare)); err != nil {
		fail("Failed to stop torrent client", err)
	} else {
		slog.Debug("Torrent client stopped.")
	}
	slog.Debug("Closing database connection...")
	if err := runUntil(l.closeDB, by(dbShare)); err != nil {
		fail("Failed to close database connection", err)
	} else {
		slog.Debug("Database connection closed.")
	}
	// Last, so the spans and logs of every step above are included. It is
	// bounded by its own 2 s limit as well, whatever the collector does. A
	// collector that is down is no reason to report a failed shutdown.
	if l.flushTelemetry != nil {
		if err := runUntil(l.flushTelemetry, by(16)); err != nil {
			slog.Warn("Failed to flush telemetry", "error", err)
		}
	}
	return errors.Join(errs...)
}

// shutdownServers shuts the servers down concurrently. A server still busy at
// deadline has its connections force-closed.
func (l *lifecycle) shutdownServers(deadline time.Time) error {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var wg sync.WaitGroup
	errs := make([]error, len(l.servers))
	for i, s := range l.servers {
		wg.Go(func() {
			err := s.Shutdown(ctx)
			if errors.Is(err, context.DeadlineExceeded) {
				_ = s.Close()
				err = errors.New("server shutdown timed out; connections force-closed")
			}
			errs[i] = err
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// waitUntil waits for done to close, failing at deadline.
func waitUntil(done <-chan struct{}, deadline time.Time) error {
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
		return errors.New("timed out")
	}
}

// runUntil runs f, failing at deadline if f has not returned (f then keeps
// running in the background; the process is about to exit).
func runUntil(f func() error, deadline time.Time) error {
	done := make(chan error, 1)
	go func() { done <- f() }()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		return errors.New("timed out")
	}
}
