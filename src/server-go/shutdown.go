package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// shutdownTimeout bounds the whole graceful shutdown, as in shutdown.ts.
const shutdownTimeout = 10 * time.Second

// server is the part of *http.Server the shutdown uses.
type server interface {
	Shutdown(context.Context) error
	Close() error
}

// lifecycle is what a graceful shutdown stops, in order.
type lifecycle struct {
	cancelBackground func()                 // stops startup background work (LoadExisting)
	stopScheduler    func() context.Context // done once a running job has returned
	servers          []server               // HTTP and HTTPS
	background       <-chan struct{}        // closed once background work has returned
	closeEngine      func() error           // flushes bitfields to the database
	closeDB          func() error
}

// shutdown stops everything in order within timeout: background work and the
// scheduler first (so a running job is canceled early), then the servers,
// then it waits for the job and background work before closing the engine
// and the database. Step failures are logged and joined; on timeout the
// servers' connections are force-closed and an error is returned.
func (l *lifecycle) shutdown(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- l.steps(ctx) }()

	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		for _, s := range l.servers {
			_ = s.Close()
		}
		return errors.Join(err, fmt.Errorf("graceful shutdown timed out after %s", timeout))
	}
	return err
}

func (l *lifecycle) steps(ctx context.Context) error {
	var errs []error
	fail := func(msg string, err error) {
		slog.Error(msg, "error", err)
		errs = append(errs, fmt.Errorf("%s: %w", msg, err))
	}

	l.cancelBackground()
	slog.Debug("Stopping scheduled background work...")
	schedStopped := l.stopScheduler()

	var wg sync.WaitGroup
	serverErrs := make([]error, len(l.servers))
	for i, s := range l.servers {
		wg.Go(func() { serverErrs[i] = s.Shutdown(ctx) })
	}
	wg.Wait()
	for _, err := range serverErrs {
		if err != nil {
			fail("Failed to close server listener", err)
		}
	}

	select {
	case <-schedStopped.Done():
		slog.Debug("Scheduled background work stopped.")
	case <-ctx.Done():
		fail("Failed to stop scheduled background work", ctx.Err())
		return errors.Join(errs...)
	}
	select {
	case <-l.background:
	case <-ctx.Done():
		fail("Failed to stop loading existing torrents", ctx.Err())
		return errors.Join(errs...)
	}

	slog.Debug("Stopping torrent client...")
	if err := l.closeEngine(); err != nil {
		fail("Failed to stop torrent client", err)
	} else {
		slog.Debug("Torrent client stopped.")
	}
	slog.Debug("Closing database connection...")
	if err := l.closeDB(); err != nil {
		fail("Failed to close database connection", err)
	} else {
		slog.Debug("Database connection closed.")
	}
	return errors.Join(errs...)
}
