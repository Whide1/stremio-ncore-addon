package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// ErrDispatchTimeout is the cancellation cause of a context from
// WithDispatchTimeout whose timer ran out.
var ErrDispatchTimeout = fmt.Errorf("fetch: network timeout: %w", context.DeadlineExceeded)

type dispatchHookKey struct{}

type dispatchHook struct {
	once  sync.Once
	mu    sync.Mutex
	timer *time.Timer
	stop  bool
	d     time.Duration
	fire  func()
}

func (h *dispatchHook) arm() {
	h.once.Do(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.stop {
			h.timer = time.AfterFunc(h.d, h.fire)
		}
	})
}

func (h *dispatchHook) disarm() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stop = true
	if h.timer != nil {
		h.timer.Stop()
	}
}

// WithDispatchTimeout returns a context that is cancelled with
// ErrDispatchTimeout d after a batch transport first dispatches a request
// carrying it to the network. Time spent waiting in the batch queue does not
// count; retries (which re-enter the queue) do not restart the timer. Without
// a batch transport in the chain the timer never starts.
func WithDispatchTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	inner, cancel := context.WithCancelCause(ctx)
	h := &dispatchHook{d: d, fire: func() { cancel(ErrDispatchTimeout) }}
	return context.WithValue(inner, dispatchHookKey{}, h), func() {
		h.disarm()
		cancel(context.Canceled)
	}
}

type traceKey struct{}

// Trace collects what a download did, for the span around it: how long its
// requests waited in the batch queue, how many times they were sent (a retry
// is another send) and the last status. A cache hit sends nothing.
type Trace struct {
	queue    atomic.Int64 // nanoseconds
	attempts atomic.Int32
	status   atomic.Int32
}

// WithTrace returns a context whose requests report into the returned Trace.
func WithTrace(ctx context.Context) (context.Context, *Trace) {
	t := &Trace{}
	return context.WithValue(ctx, traceKey{}, t), t
}

func (t *Trace) Queue() time.Duration { return time.Duration(t.queue.Load()) }
func (t *Trace) Attempts() int        { return int(t.attempts.Load()) }

// Status is the HTTP status of the last response, or 0 when there was none.
func (t *Trace) Status() int { return int(t.status.Load()) }

type batchWaiter struct {
	ready chan struct{} // closed when the request may start
}

type batchTransport struct {
	next  http.RoundTripper
	size  int
	delay time.Duration

	mu        sync.Mutex
	queue     []*batchWaiter
	active    int
	scheduled bool
}

// NewBatch limits next to batches of at most size requests started
// together. The next batch starts delay after every request of the current
// batch has finished; when idle the first batch starts at once. A request
// finishes when its response body is closed or fully read, or when the round
// trip fails. Callers must close response bodies, or the queue stalls.
func NewBatch(next http.RoundTripper, size int, delay time.Duration) http.RoundTripper {
	if size < 1 || delay < 0 {
		panic("fetch: batch size must be positive and delay non-negative")
	}
	return &batchTransport{next: next, size: size, delay: delay}
}

// schedule starts the next batch after d unless one is pending or running.
// Caller holds b.mu.
func (b *batchTransport) schedule(d time.Duration) {
	if b.scheduled || b.active > 0 || len(b.queue) == 0 {
		return
	}
	b.scheduled = true
	time.AfterFunc(d, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.scheduled = false
		n := min(b.size, len(b.queue))
		batch := b.queue[:n]
		b.queue = append([]*batchWaiter(nil), b.queue[n:]...)
		b.active = n
		for _, w := range batch {
			close(w.ready)
		}
	})
}

func (b *batchTransport) finish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	b.schedule(b.delay)
}

// leave removes w from the queue; false means it was already started.
func (b *batchTransport) leave(w *batchWaiter) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, q := range b.queue {
		if q == w {
			b.queue = append(b.queue[:i], b.queue[i+1:]...)
			return true
		}
	}
	return false
}

func (b *batchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	queued := time.Now()
	w := &batchWaiter{ready: make(chan struct{})}
	b.mu.Lock()
	b.queue = append(b.queue, w)
	b.schedule(0)
	b.mu.Unlock()

	select {
	case <-w.ready:
	case <-ctx.Done():
		if b.leave(w) {
			return nil, context.Cause(ctx)
		}
		// Started at the same moment: it holds a slot, so run it through
		// and let the round trip fail on the done context.
	}

	if h, ok := ctx.Value(dispatchHookKey{}).(*dispatchHook); ok {
		h.arm()
	}
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		t.queue.Add(int64(time.Since(queued)))
		t.attempts.Add(1)
	}
	resp, err := b.next.RoundTrip(req)
	if err != nil {
		b.finish()
		return nil, err
	}
	resp.Body = &finishBody{ReadCloser: resp.Body, onFinish: b.finish}
	return resp, nil
}

// finishBody calls onFinish once, at EOF or Close, whichever comes first.
type finishBody struct {
	io.ReadCloser
	once     sync.Once
	onFinish func()
}

func (f *finishBody) Read(p []byte) (int, error) {
	n, err := f.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		f.once.Do(f.onFinish)
	}
	return n, err
}

func (f *finishBody) Close() error {
	err := f.ReadCloser.Close()
	f.once.Do(f.onFinish)
	return err
}
