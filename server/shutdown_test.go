package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder records the order of shutdown steps.
type recorder struct {
	mu    sync.Mutex
	steps []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, s)
}

func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.steps)
}

// startServer serves h on a loopback port.
func startServer(t *testing.T, h http.Handler) (*http.Server, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv, ln.Addr().String()
}

func doneCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// fakeServer records its shutdown.
type fakeServer struct {
	rec  *recorder
	name string
}

func (f *fakeServer) Shutdown(context.Context) error { f.rec.add(f.name + " shutdown"); return nil }
func (f *fakeServer) Close() error                   { f.rec.add(f.name + " close"); return nil }

func testLifecycle(rec *recorder, servers ...server) *lifecycle {
	bgDone := make(chan struct{})
	return &lifecycle{
		stopStreams:      func() { rec.add("stop streams") },
		cancelBackground: func() { rec.add("cancel background"); close(bgDone) },
		stopScheduler:    func() context.Context { rec.add("stop scheduler"); return doneCtx() },
		servers:          servers,
		background:       bgDone,
		closeEngine:      func() error { rec.add("close engine"); return nil },
		closeDB:          func() error { rec.add("close db"); return nil },
	}
}

func TestShutdownOrder(t *testing.T) {
	rec := &recorder{}
	l := testLifecycle(rec, &fakeServer{rec: rec, name: "http"}, &fakeServer{rec: rec, name: "https"})

	if err := l.shutdown(time.Second); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	got := rec.list()
	// The two servers shut down concurrently.
	if len(got) == 7 && got[3] > got[4] {
		got[3], got[4] = got[4], got[3]
	}
	want := []string{"stop streams", "cancel background", "stop scheduler", "http shutdown", "https shutdown", "close engine", "close db"}
	if !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

func TestShutdownWaitsForSchedulerAndBackgroundBeforeEngine(t *testing.T) {
	rec := &recorder{}
	schedCtx, schedDone := context.WithCancel(context.Background())
	bgDone := make(chan struct{})
	l := &lifecycle{
		cancelBackground: func() {
			go func() { time.Sleep(50 * time.Millisecond); rec.add("background joined"); close(bgDone) }()
		},
		stopScheduler: func() context.Context {
			go func() { time.Sleep(30 * time.Millisecond); rec.add("job returned"); schedDone() }()
			return schedCtx
		},
		background:  bgDone,
		closeEngine: func() error { rec.add("close engine"); return nil },
		closeDB:     func() error { rec.add("close db"); return nil },
	}
	if err := l.shutdown(time.Second); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	want := []string{"job returned", "background joined", "close engine", "close db"}
	if got := rec.list(); !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

func TestShutdownWaitsForTheTorboxWorkBeforeTheDatabase(t *testing.T) {
	for name, set := range map[string]func(*lifecycle, func() context.Context){
		"cleanup":        func(l *lifecycle, stop func() context.Context) { l.stopCleanup = stop },
		"canceled plays": func(l *lifecycle, stop func() context.Context) { l.stopFinisher = stop },
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			l := testLifecycle(rec)
			ctx, done := context.WithCancel(context.Background())
			set(l, func() context.Context {
				rec.add("stop")
				go func() { time.Sleep(40 * time.Millisecond); rec.add("returned"); done() }()
				return ctx
			})
			if err := l.shutdown(time.Second); err != nil {
				t.Fatalf("shutdown: %v", err)
			}
			got := rec.list()
			i, j, k := slices.Index(got, "stop"), slices.Index(got, "returned"), slices.Index(got, "close engine")
			if i < 0 || j < i || k < j || slices.Index(got, "close db") < j {
				t.Errorf("steps = %v: it must be stopped, then awaited, before the engine and database close", got)
			}
		})
	}
}

func TestShutdownReportsStepErrorsAndKeepsGoing(t *testing.T) {
	rec := &recorder{}
	l := testLifecycle(rec)
	l.closeEngine = func() error { rec.add("close engine"); return errors.New("engine boom") }
	l.closeDB = func() error { rec.add("close db"); return errors.New("db boom") }

	err := l.shutdown(time.Second)
	if err == nil || !strings.Contains(err.Error(), "engine boom") || !strings.Contains(err.Error(), "db boom") {
		t.Fatalf("err = %v, want both failures", err)
	}
	if got := rec.list(); !slices.Contains(got, "close db") {
		t.Errorf("database not closed after an engine failure: %v", got)
	}
}

func TestShutdownTimeoutForceClosesConnections(t *testing.T) {
	rec := &recorder{}
	release := make(chan struct{})
	defer close(release)
	inHandler := make(chan struct{})
	srv, addr := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inHandler)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	clientErr := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/")
		if err == nil {
			resp.Body.Close()
		}
		clientErr <- err
	}()
	<-inHandler

	l := testLifecycle(rec, srv)
	start := time.Now()
	err := l.shutdown(200 * time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("shutdown took %v", d)
	}
	select {
	case err := <-clientErr:
		if err == nil {
			t.Error("in-flight request completed normally; want the connection force-closed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight connection was not force-closed")
	}
}

func TestShutdownTimeoutWhenEngineHangs(t *testing.T) {
	rec := &recorder{}
	hang := make(chan struct{})
	defer close(hang)
	l := testLifecycle(rec)
	l.closeEngine = func() error { <-hang; return nil }

	start := time.Now()
	if err := l.shutdown(100 * time.Millisecond); err == nil {
		t.Fatal("want a timeout error")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("shutdown took %v", d)
	}
}

// A streaming response (or a request waiting for a torrent) only ends when
// the stopping context is canceled. Canceling it first lets the servers
// drain at once, so the engine and the database still get closed.
func TestShutdownEndsStreamsFirst(t *testing.T) {
	rec := &recorder{}
	stopping, stopStreams := context.WithCancel(context.Background())
	inHandler := make(chan struct{})
	srv, addr := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		_ = http.NewResponseController(w).Flush()
		close(inHandler)
		select { // a stream whose next bytes never arrive
		case <-stopping.Done():
		case <-r.Context().Done():
		}
	}))
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, err := http.Get("http://" + addr + "/")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	<-inHandler

	l := testLifecycle(rec, srv)
	l.stopStreams = func() { rec.add("stop streams"); stopStreams() }
	start := time.Now()
	if err := l.shutdown(4 * time.Second); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("shutdown took %v; the stream should end as soon as stopping is canceled", d)
	}
	got := rec.list()
	if len(got) == 0 || got[0] != "stop streams" || !slices.Contains(got, "close engine") || !slices.Contains(got, "close db") {
		t.Errorf("steps = %v", got)
	}
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Fatal("client still streaming after shutdown")
	}
}

// blockingServer's Shutdown never drains: it returns when its context ends.
type blockingServer struct{ rec *recorder }

func (b *blockingServer) Shutdown(ctx context.Context) error {
	<-ctx.Done()
	b.rec.add("server shutdown timed out")
	return ctx.Err()
}

func (b *blockingServer) Close() error { b.rec.add("server close"); return nil }

// When the servers must be force-closed, the engine and the database are
// still closed with the rest of the budget, and the shutdown reports it.
func TestShutdownClosesEngineAfterServerForceClose(t *testing.T) {
	rec := &recorder{}
	l := testLifecycle(rec, &blockingServer{rec: rec})
	start := time.Now()
	err := l.shutdown(400 * time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "force-closed") {
		t.Fatalf("err = %v, want a force-close error", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("shutdown took %v", d)
	}
	want := []string{"stop streams", "cancel background", "stop scheduler", "server shutdown timed out", "server close", "close engine", "close db"}
	if got := rec.list(); !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

// A hung scheduler job does not keep the engine and the database open.
func TestShutdownClosesEngineWhenSchedulerHangs(t *testing.T) {
	rec := &recorder{}
	l := testLifecycle(rec)
	never := context.Background()
	l.stopScheduler = func() context.Context { rec.add("stop scheduler"); return never }
	err := l.shutdown(200 * time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "scheduled background work") {
		t.Fatalf("err = %v", err)
	}
	if got := rec.list(); !slices.Contains(got, "close engine") || !slices.Contains(got, "close db") {
		t.Errorf("steps = %v", got)
	}
}

// The telemetry flush is the last step. One that hangs ends with the budget,
// and a collector that is down does not make the shutdown fail.
func TestShutdownFlushesTelemetryLastAndGivesUpWhenItHangs(t *testing.T) {
	rec := &recorder{}
	l := testLifecycle(rec)
	l.flushTelemetry = func() error { rec.add("flush telemetry"); return nil }
	if err := l.shutdown(time.Second); err != nil {
		t.Fatal(err)
	}
	if got := rec.list(); got[len(got)-1] != "flush telemetry" || got[len(got)-2] != "close db" {
		t.Errorf("steps = %v", got)
	}

	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	l = testLifecycle(&recorder{})
	l.flushTelemetry = func() error { <-hang; return nil }
	start := time.Now()
	if err := l.shutdown(400 * time.Millisecond); err != nil {
		t.Errorf("a hanging flush failed the shutdown: %v", err)
	}
	if d := time.Since(start); d > 700*time.Millisecond {
		t.Errorf("shutdown took %v", d)
	}

	l = testLifecycle(&recorder{})
	l.flushTelemetry = func() error { return errors.New("connection refused") }
	if err := l.shutdown(time.Second); err != nil {
		t.Errorf("a failed flush failed the shutdown: %v", err)
	}
}

func TestShutdownBudgetFitsDockerStop(t *testing.T) {
	// docker stop sends SIGKILL after 10 s by default.
	if shutdownTimeout > 8*time.Second {
		t.Fatalf("shutdownTimeout = %v, want at most 8s", shutdownTimeout)
	}
}
