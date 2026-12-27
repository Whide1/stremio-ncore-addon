package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newTestTransport returns a private base transport so tests do not share
// idle connections, closed at test end.
func newTestTransport(t *testing.T) *http.Transport {
	t.Helper()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(tr.CloseIdleConnections)
	return tr
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func get(t *testing.T, rt http.RoundTripper, ctx context.Context, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rt.RoundTrip(req)
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---- cache ----

func TestCacheHitsWithinTTL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Test", "yes")
		io.WriteString(w, "hello")
	}))
	defer srv.Close()
	rt := NewCache(newTestTransport(t), time.Minute)

	for i := 0; i < 2; i++ {
		resp, err := get(t, rt, context.Background(), srv.URL+"/a?x=1")
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, resp); got != "hello" {
			t.Fatalf("body %d = %q", i, got)
		}
		if resp.StatusCode != 200 || resp.Header.Get("X-Test") != "yes" {
			t.Fatalf("resp %d: status %d header %q", i, resp.StatusCode, resp.Header.Get("X-Test"))
		}
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("server hits = %d, want 1", n)
	}
	// A different query is a different key.
	resp, err := get(t, rt, context.Background(), srv.URL+"/a?x=2")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if n := hits.Load(); n != 2 {
		t.Fatalf("server hits = %d, want 2", n)
	}
}

func TestCacheSkipsNon2xx(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()
	rt := NewCache(newTestTransport(t), time.Minute)
	for i := 0; i < 2; i++ {
		resp, err := get(t, rt, context.Background(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
		if resp.StatusCode != 404 {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("server hits = %d, want 2", n)
	}
}

func TestCacheSkipsPOST(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	rt := NewCache(newTestTransport(t), time.Minute)
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("x"))
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("server hits = %d, want 2", n)
	}
}

func TestCacheExpires(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "v")
	}))
	defer srv.Close()
	now := time.Unix(1000, 0)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	rt := newCache(newTestTransport(t), 15*time.Minute, clock)

	fetch := func() {
		resp, err := get(t, rt, context.Background(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
	}
	fetch()
	mu.Lock()
	now = now.Add(15*time.Minute - time.Second)
	mu.Unlock()
	fetch()
	if n := hits.Load(); n != 1 {
		t.Fatalf("hits before expiry = %d, want 1", n)
	}
	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()
	fetch()
	if n := hits.Load(); n != 2 {
		t.Fatalf("hits after expiry = %d, want 2", n)
	}
}

// ---- retry ----

func TestRetryOn503ThenOK(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	rt := NewRetry(newTestTransport(t), 2, 10*time.Millisecond, 2)
	resp, err := get(t, rt, context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, resp); resp.StatusCode != 200 || got != "ok" {
		t.Fatalf("status %d body %q", resp.StatusCode, got)
	}
	if n := hits.Load(); n != 3 {
		t.Fatalf("hits = %d, want 3", n)
	}
}

func TestRetryGivesUpAfterMaxRetries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	rt := NewRetry(newTestTransport(t), 2, time.Millisecond, 2)
	resp, err := get(t, rt, context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if n := hits.Load(); n != 3 {
		t.Fatalf("hits = %d, want 3", n)
	}
}

func TestRetryOnNetworkError(t *testing.T) {
	var calls atomic.Int32
	next := rtFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("connection reset")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})
	rt := NewRetry(next, 2, time.Millisecond, 2)
	resp, err := get(t, rt, context.Background(), "http://example.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestRetryHonoursRetryAfter(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var times []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		n := len(times)
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	rt := NewRetry(newTestTransport(t), 2, 10*time.Millisecond, 2)
	start := time.Now()
	resp, err := get(t, rt, context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(times) != 2 {
		t.Fatalf("hits = %d, want 2", len(times))
	}
	if gap := times[1].Sub(times[0]); gap < time.Second {
		t.Fatalf("gap = %v, want >= 1s", gap)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("took %v, want < 2s", el)
	}
}

func TestRetryStopsWhenContextDone(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	rt := NewRetry(newTestTransport(t), 2, time.Second, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := get(t, rt, ctx, srv.URL)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Fatalf("took %v", el)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("hits = %d, want 1", n)
	}
}

func TestNoRetryOnPOST(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	rt := NewRetry(newTestTransport(t), 2, time.Millisecond, 2)
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("x"))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if n := hits.Load(); n != 1 {
		t.Fatalf("hits = %d, want 1", n)
	}
}

func TestNoRetryOn404(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	rt := NewRetry(newTestTransport(t), 2, time.Millisecond, 2)
	resp, err := get(t, rt, context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if n := hits.Load(); n != 1 {
		t.Fatalf("hits = %d, want 1", n)
	}
}

// ---- batch ----

func TestBatchLimitsConcurrency(t *testing.T) {
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	var starts, ends []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		starts = append(starts, time.Now())
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		inFlight--
		ends = append(ends, time.Now())
		mu.Unlock()
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	rt := NewBatch(newTestTransport(t), 15, 200*time.Millisecond)

	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			resp, err := rt.RoundTrip(req)
			if err != nil {
				errs <- err
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if maxInFlight > 15 {
		t.Fatalf("max in flight = %d, want <= 15", maxInFlight)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })
	sort.Slice(ends, func(i, j int) bool { return ends[i].Before(ends[j]) })
	// The first batch may start before all 40 goroutines queue (as in TS), so
	// batches are found by clustering start times: requests of one batch
	// start together, batches are >= 250 ms apart (50 ms work + 200 ms delay).
	var batches [][]time.Time
	for i, s := range starts {
		if i == 0 || s.Sub(starts[i-1]) > 100*time.Millisecond {
			batches = append(batches, nil)
		}
		batches[len(batches)-1] = append(batches[len(batches)-1], s)
	}
	if len(batches) < 3 {
		t.Fatalf("got %d batches, want >= 3", len(batches))
	}
	seen := 0
	for k, b := range batches {
		if len(b) > 15 {
			t.Fatalf("batch %d has %d requests, want <= 15", k, len(b))
		}
		seen += len(b)
		if k == len(batches)-1 {
			break
		}
		// Every request of batch k has ended before batch k+1 starts,
		// with at least the delay in between.
		lastEnd, nextStart := ends[seen-1], starts[seen]
		if gap := nextStart.Sub(lastEnd); gap < 200*time.Millisecond {
			t.Fatalf("gap before batch %d = %v, want >= 200ms", k+1, gap)
		}
	}
}

func TestBatchQueuedContextCancelled(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			<-release
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	defer close(release)
	rt := NewBatch(newTestTransport(t), 1, 0)

	holdDone := make(chan *http.Response, 1)
	go func() {
		resp, err := get(t, rt, context.Background(), srv.URL+"/hold")
		if err != nil {
			t.Error(err)
		}
		holdDone <- resp
	}()
	time.Sleep(50 * time.Millisecond) // let /hold get dispatched

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := get(t, rt, ctx, srv.URL+"/queued")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if el := time.Since(start); el > 300*time.Millisecond {
		t.Fatalf("cancelled request took %v", el)
	}

	release <- struct{}{}
	resp := <-holdDone
	if resp != nil {
		readAll(t, resp)
	}
	// The queue still moves after the cancelled request left it.
	resp, err = get(t, rt, context.Background(), srv.URL+"/after")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
}

func TestBatchClosedUnreadBodyCountsAsFinished(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("x", 1<<16))
	}))
	defer srv.Close()
	rt := NewBatch(newTestTransport(t), 1, 0)
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		resp, err := get(t, rt, ctx, srv.URL)
		cancel()
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		resp.Body.Close() // never read
	}
}

func TestBatchErrorCountsAsFinished(t *testing.T) {
	var calls atomic.Int32
	next := rtFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("boom")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})
	rt := NewBatch(next, 1, 0)
	if _, err := get(t, rt, context.Background(), "http://example.invalid/"); err == nil {
		t.Fatal("want error")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resp, err := get(t, rt, ctx, "http://example.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
}

func TestDispatchTimeoutExcludesQueueTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			time.Sleep(300 * time.Millisecond)
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	rt := NewBatch(newTestTransport(t), 1, 0)

	holdDone := make(chan struct{})
	go func() {
		defer close(holdDone)
		resp, err := get(t, rt, context.Background(), srv.URL+"/hold")
		if err != nil {
			t.Error(err)
			return
		}
		readAll(t, resp)
	}()
	time.Sleep(20 * time.Millisecond)

	ctx, cancel := WithDispatchTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	resp, err := get(t, rt, ctx, srv.URL+"/fast")
	if err != nil {
		t.Fatalf("queued request failed: %v", err)
	}
	if got := readAll(t, resp); got != "ok" {
		t.Fatalf("body = %q", got)
	}
	<-holdDone
}

func TestDispatchTimeoutFiresAfterDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	rt := NewBatch(newTestTransport(t), 1, 0)
	ctx, cancel := WithDispatchTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := get(t, rt, ctx, srv.URL)
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context error", err)
	}
	if !errors.Is(context.Cause(ctx), ErrDispatchTimeout) {
		t.Fatalf("cause = %v, want ErrDispatchTimeout", context.Cause(ctx))
	}
	if el := time.Since(start); el < 100*time.Millisecond || el > 600*time.Millisecond {
		t.Fatalf("took %v", el)
	}
}

func TestDispatchTimeoutCoversRetries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		select {
		case <-time.After(250 * time.Millisecond):
			io.WriteString(w, "late")
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	// 150 ms backoff + 250 ms second attempt > 300 ms timeout; only a timer
	// re-armed by the retry would let it succeed.
	rt := NewRetry(NewBatch(newTestTransport(t), 1, 0), 2, 150*time.Millisecond, 2)
	ctx, cancel := WithDispatchTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	resp, err := get(t, rt, ctx, srv.URL)
	if err == nil {
		readAll(t, resp)
		t.Fatal("want timeout error")
	}
	if !errors.Is(context.Cause(ctx), ErrDispatchTimeout) {
		t.Fatalf("cause = %v", context.Cause(ctx))
	}
}

// ---- torrent fetcher ----

func goldenInfoHash(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../torrentfile/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g map[string]struct {
		InfoHash string `json:"infoHash"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g["one-battle.torrent"].InfoHash
}

func TestDownloadParses(t *testing.T) {
	body, err := os.ReadFile("../torrentfile/testdata/one-battle.torrent")
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(body)
	}))
	defer srv.Close()
	f := NewTorrentFetcher()
	for i := 0; i < 2; i++ {
		raw, d, err := f.Download(context.Background(), srv.URL+"/torrent?id=1&key=k")
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) != len(body) {
			t.Fatalf("raw len = %d, want %d", len(raw), len(body))
		}
		if want := goldenInfoHash(t); d.InfoHash != want {
			t.Fatalf("info hash = %q, want %q", d.InfoHash, want)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("server hits = %d, want 1 (second download cached)", n)
	}
}

func TestDownloadErrorHidesQuery(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	f := NewTorrentFetcher()
	_, _, err := f.Download(context.Background(), srv.URL+"/dl?key=secret")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaks query: %v", err)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("error lacks status: %v", err)
	}
}

func TestDownloadNetworkErrorHidesQuery(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // connection refused from now on
	f := NewTorrentFetcher()
	f.Timeout = time.Second
	_, _, err := f.Download(context.Background(), url+"/dl?key=secret")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaks query: %v", err)
	}
}

func TestDownloadMalformedRedirectHidesQuery(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://%zz/"+r.URL.RawQuery)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	f := NewTorrentFetcher()
	f.Timeout = time.Second
	_, _, err := f.Download(context.Background(), srv.URL+"/dl?key=secret")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaks the passkey: %v", err)
	}
}

func TestDownloadRejectsGarbage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html>not a torrent</html>")
	}))
	defer srv.Close()
	_, _, err := NewTorrentFetcher().Download(context.Background(), srv.URL+"/dl?key=secret")
	if err == nil {
		t.Fatal("want parse error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaks query: %v", err)
	}
}

func TestNewCachedClientCaches(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "page")
	}))
	defer srv.Close()
	c := NewCachedClient(time.Minute)
	for i := 0; i < 2; i++ {
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("hits = %d, want 1", n)
	}
}

func TestCacheIfKeepsOnlyWhenPredicateTrue(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, r.URL.Query().Get("body"))
	}))
	defer srv.Close()
	var seen []string
	var mu sync.Mutex
	keep := func(resp *http.Response, body []byte) bool {
		mu.Lock()
		seen = append(seen, string(body))
		mu.Unlock()
		return resp.StatusCode == 200 && string(body) == "good"
	}
	rt := NewCacheIf(newTestTransport(t), time.Minute, keep)

	for i := 0; i < 2; i++ {
		resp, err := get(t, rt, context.Background(), srv.URL+"/?body=bad")
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, resp); got != "bad" {
			t.Fatalf("body %d = %q, want the uncached body replayed", i, got)
		}
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("not kept: server hits = %d, want 2", n)
	}

	for i := 0; i < 2; i++ {
		resp, err := get(t, rt, context.Background(), srv.URL+"/?body=good")
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, resp); got != "good" {
			t.Fatalf("body %d = %q", i, got)
		}
	}
	if n := hits.Load(); n != 3 {
		t.Fatalf("kept: server hits = %d, want 3", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("predicate calls = %v, want 3 (not on cache hits)", seen)
	}
}

func TestCacheIfNeverAsksForNon2xx(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	rt := NewCacheIf(newTestTransport(t), time.Minute, func(*http.Response, []byte) bool {
		t.Error("predicate called for a non-2xx response")
		return true
	})
	for i := 0; i < 2; i++ {
		resp, err := get(t, rt, context.Background(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("server hits = %d, want 2", n)
	}
}

func TestNewCachedClientIf(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, r.URL.Path)
	}))
	defer srv.Close()
	c := NewCachedClientIf(time.Minute, func(_ *http.Response, b []byte) bool { return string(b) == "/keep" })
	for _, p := range []string{"/keep", "/keep", "/drop", "/drop"} {
		resp, err := c.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, resp); got != p {
			t.Fatalf("body = %q, want %q", got, p)
		}
	}
	if n := hits.Load(); n != 3 {
		t.Fatalf("hits = %d, want 3", n)
	}
}
