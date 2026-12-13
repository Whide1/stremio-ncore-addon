package main

import (
	"context"
	"errors"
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
	if len(got) == 6 && got[2] > got[3] {
		got[2], got[3] = got[3], got[2]
	}
	want := []string{"cancel background", "stop scheduler", "http shutdown", "https shutdown", "close engine", "close db"}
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
