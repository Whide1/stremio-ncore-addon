package playback

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// finishTimeout bounds the background work for one canceled click. It leaves
// room for an upload that has just begun (2 minutes).
const finishTimeout = 3 * time.Minute

// Finisher finishes clicks whose request was canceled before TorBox answered.
// The upload goes on without the request, so somebody must still note what is
// being watched and have a queued torrent started. Stop ends it.
type Finisher struct {
	ctx    context.Context // canceled by Stop
	cancel context.CancelFunc

	mu      sync.Mutex // orders running.Add before running.Wait
	stopped bool
	running sync.WaitGroup
}

func NewFinisher() *Finisher {
	f := &Finisher{}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	return f
}

// run calls job on its own goroutine, with the values of ctx but not its
// cancellation. After Stop it does nothing.
func (f *Finisher) run(ctx context.Context, job func(ctx context.Context)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		return
	}
	f.running.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
		defer cancel()
		defer context.AfterFunc(f.ctx, cancel)()
		defer func() {
			// Unlike in a handler, a panic here would end the process.
			if p := recover(); p != nil {
				slog.ErrorContext(ctx, "Finishing a canceled TorBox play panicked", "panic", p)
			}
		}()
		job(ctx)
	})
}

// Stop cancels the running work and accepts no more. The returned context is
// done once that work has ended; callers bound the wait themselves.
func (f *Finisher) Stop() context.Context {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	f.cancel()
	ctx, done := context.WithCancel(context.Background())
	go func() {
		f.running.Wait()
		done()
	}()
	return ctx
}
