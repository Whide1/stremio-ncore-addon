package torrentengine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// fixture is a multi-file torrent whose data lives in <root>/<name>/….
type fixture struct {
	root, name string
	files      map[string][]byte // keyed by path relative to the torrent dir
	torrent    []byte
	pieces     int
}

func makeFixture(t *testing.T, pieceLen int64, files map[string]int) fixture {
	t.Helper()
	root := t.TempDir()
	fx := fixture{root: root, name: "Some.Show.S01", files: map[string][]byte{}}
	rng := rand.New(rand.NewChaCha8([32]byte{1, 2, 3}))
	for p, size := range files {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		full := filepath.Join(root, fx.name, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
		fx.files[p] = data
	}
	info := metainfo.Info{PieceLength: pieceLen}
	if err := info.BuildFromFilePath(filepath.Join(root, fx.name)); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := (&metainfo.MetaInfo{InfoBytes: ib}).Write(&buf); err != nil {
		t.Fatal(err)
	}
	fx.torrent = buf.Bytes()
	fx.pieces = info.NumPieces()
	return fx
}

func (fx fixture) fullBitfield() Bitfield {
	bf := NewBitfield(fx.pieces)
	for i := 0; i < fx.pieces; i++ {
		bf.Set(i, true)
	}
	return bf
}

type bfRecorder struct {
	mu    sync.Mutex
	calls []Bitfield
}

func (r *bfRecorder) record(_ string, bf Bitfield) {
	r.mu.Lock()
	r.calls = append(r.calls, bf)
	r.mu.Unlock()
}

func (r *bfRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *bfRecorder) last() Bitfield {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return nil
	}
	return r.calls[len(r.calls)-1]
}

func newTestEngine(t *testing.T, dir string, mod func(*Config)) *Engine {
	t.Helper()
	cfg := Config{
		DownloadsDir:     dir,
		ListenPort:       0,
		PreloadTorrent:   0.9,
		PreloadFile:      0.2,
		NoDHT:            true,
		DisableTrackers:  true,
		NoPortForwarding: true,
		DisableIPv6:      true,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if testing.Verbose() {
		cfg.Logger = slog.Default()
	}
	if mod != nil {
		mod(&cfg)
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func connect(leecher *Torrent, seeder *Engine) {
	leecher.t.AddPeers([]torrent.PeerInfo{{
		Addr:    &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: seeder.client.LocalPort()},
		Trusted: true,
	}})
}

func fileByPath(t *testing.T, tor *Torrent, p string) File {
	t.Helper()
	for _, f := range tor.Files() {
		if f.Path() == tor.Name()+"/"+p {
			return f
		}
	}
	t.Fatalf("no file %q in %v", p, tor.Files())
	return File{}
}

func addSeeder(t *testing.T, fx fixture, onBF func(string, Bitfield)) (*Engine, *Torrent) {
	t.Helper()
	e := newTestEngine(t, fx.root, func(c *Config) { c.OnBitfield = onBF })
	tor, err := e.Add(context.Background(), fx.torrent, fx.fullBitfield())
	if err != nil {
		t.Fatal(err)
	}
	return e, tor
}

func readAtCtx(ctx context.Context, f File, off int64, n int) ([]byte, error) {
	r := f.NewReader(ctx)
	defer r.Close()
	if _, err := r.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	_, err := io.ReadFull(r, buf)
	return buf, err
}

func TestStreamFromPeer(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	seeder, _ := addSeeder(t, fx, nil)

	dl := t.TempDir()
	leecher := newTestEngine(t, dl, nil)
	tor, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tor.InfoHash() == "" || tor.Name() != fx.name || tor.Length() != (100<<10)+(1<<20) {
		t.Fatalf("bad torrent: %q %q %d", tor.InfoHash(), tor.Name(), tor.Length())
	}
	if tor.BytesCompleted() != 0 || tor.Progress() != 0 {
		t.Fatalf("leecher starts with data: %d", tor.BytesCompleted())
	}
	if len(tor.Files()) != 2 {
		t.Fatalf("files = %v", tor.Files())
	}
	again, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil || again != tor {
		t.Fatalf("Add not idempotent: %v %v", again, err)
	}
	if got, ok := leecher.Get(tor.InfoHash()); !ok || got != tor {
		t.Fatal("Get failed")
	}
	if l := leecher.List(); len(l) != 1 || l[0] != tor {
		t.Fatalf("List = %v", l)
	}
	connect(tor, seeder)

	f := fileByPath(t, tor, "sub/b.bin")
	if f.Name() != "b.bin" || f.Length() != 1<<20 {
		t.Fatalf("file = %q %d", f.Name(), f.Length())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const off = 512 << 10
	got, err := readAtCtx(ctx, f, off, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, fx.files["sub/b.bin"][off:off+64<<10]) {
		t.Fatal("data mismatch")
	}
	if _, err := os.Stat(filepath.Join(dl, fx.name, "sub", "b.bin")); err != nil {
		t.Fatalf("WebTorrent layout: %v", err)
	}
	if f.Progress() <= 0 || tor.Progress() <= 0 {
		t.Fatalf("progress not updated: %v %v", f.Progress(), tor.Progress())
	}
	matches, _ := filepath.Glob(filepath.Join(dl, "*", "*", "*.part"))
	if len(matches) != 0 {
		t.Fatalf("part files: %v", matches)
	}
}

func TestSingleFileLayout(t *testing.T) {
	root := t.TempDir()
	data := bytes.Repeat([]byte("x"), 70<<10)
	if err := os.WriteFile(filepath.Join(root, "movie.mkv"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(filepath.Join(root, "movie.mkv")); err != nil {
		t.Fatal(err)
	}
	ib, _ := bencode.Marshal(info)
	var buf bytes.Buffer
	_ = (&metainfo.MetaInfo{InfoBytes: ib}).Write(&buf)
	bf := NewBitfield(info.NumPieces())
	for i := 0; i < info.NumPieces(); i++ {
		bf.Set(i, true)
	}
	e := newTestEngine(t, root, nil)
	tor, err := e.Add(context.Background(), buf.Bytes(), bf)
	if err != nil {
		t.Fatal(err)
	}
	files := tor.Files()
	if len(files) != 1 || files[0].Path() != "movie.mkv" || files[0].Name() != "movie.mkv" {
		t.Fatalf("files = %+v", files)
	}
	if tor.Progress() != 1 || files[0].Progress() != 1 {
		t.Fatalf("existing <downloads>/<name> not picked up: %v", tor.Progress())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := readAtCtx(ctx, files[0], 0, len(data))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read: %v", err)
	}
}

func TestResumeFromBitfield(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	var rec bfRecorder
	seeder := newTestEngine(t, fx.root, func(c *Config) { c.OnBitfield = rec.record })
	// WebTorrent's bitfield buffers may be longer than ceil(pieces/8).
	padded := append(fx.fullBitfield(), make([]byte, 16)...)
	st, err := seeder.Add(context.Background(), fx.torrent, padded)
	if err != nil {
		t.Fatal(err)
	}
	// Complete straight away: no verification pass over the data.
	if st.BytesCompleted() != st.Length() || st.Progress() != 1 {
		t.Fatalf("seeder not complete on add: %d/%d", st.BytesCompleted(), st.Length())
	}

	leecher := newTestEngine(t, t.TempDir(), nil)
	tor, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	connect(tor, seeder)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := readAtCtx(ctx, fileByPath(t, tor, "a.bin"), 0, 100<<10)
	if err != nil || !bytes.Equal(got, fx.files["a.bin"]) {
		t.Fatalf("read: %v", err)
	}
	if n := rec.count(); n != 0 {
		t.Fatalf("seeder OnBitfield called %d times before serving", n)
	}
}

func TestOnBitfieldPersists(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	seeder, _ := addSeeder(t, fx, nil)
	var rec bfRecorder
	leecher := newTestEngine(t, t.TempDir(), func(c *Config) {
		c.OnBitfield = rec.record
		c.PreloadFile = 2 // never
		c.PreloadTorrent = 2
	})
	tor, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	connect(tor, seeder)
	f := fileByPath(t, tor, "a.bin")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := readAtCtx(ctx, f, 0, int(f.Length())); err != nil {
		t.Fatal(err)
	}
	// a.bin is 100 KiB at offset 0 with 32 KiB pieces: pieces 0-3.
	covered := func() bool {
		bf := rec.last()
		for i := 0; i < 4; i++ {
			if !bf.Get(i) {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(5 * time.Second)
	for !covered() {
		if time.Now().After(deadline) {
			t.Fatalf("OnBitfield never covered a.bin: %x (%d calls)", []byte(rec.last()), rec.count())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(rec.last()) != (fx.pieces+7)/8 {
		t.Fatalf("bitfield length %d, want %d", len(rec.last()), (fx.pieces+7)/8)
	}
}

func TestPreloadFileThreshold(t *testing.T) {
	fx := makeFixture(t, 64<<10, map[string]int{"small.bin": 64 << 10, "big.bin": 4 << 20})
	seeder, _ := addSeeder(t, fx, nil)
	leecher := newTestEngine(t, t.TempDir(), func(c *Config) { c.PreloadFile = 0.2 })
	leecher.readahead = 64 << 10
	tor, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	connect(tor, seeder)
	f := fileByPath(t, tor, "big.bin")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := readAtCtx(ctx, f, 0, int(f.Length()*3/10)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for f.Progress() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("file not preloaded: progress %v", f.Progress())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestPreloadTorrentThreshold(t *testing.T) {
	fx := makeFixture(t, 64<<10, map[string]int{"a.bin": 64 << 10, "b.bin": 1 << 20})
	seeder, _ := addSeeder(t, fx, nil)
	leecher := newTestEngine(t, t.TempDir(), func(c *Config) {
		c.PreloadTorrent = 0.5
		c.PreloadFile = 2
	})
	leecher.readahead = 64 << 10
	tor, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	connect(tor, seeder)
	f := fileByPath(t, tor, "b.bin")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := readAtCtx(ctx, f, 0, int(f.Length()*6/10)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for tor.Progress() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("torrent not preloaded: progress %v", tor.Progress())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestMissingFilesWithFullBitfield(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	want := fx.files["sub/b.bin"][256<<10 : 320<<10]

	t.Run("missing before add, peer available", func(t *testing.T) {
		seeder, _ := addSeeder(t, fx, nil)
		dl := t.TempDir() // no data at all
		leecher := newTestEngine(t, dl, nil)
		tor, err := leecher.Add(context.Background(), fx.torrent, fx.fullBitfield())
		if err != nil {
			t.Fatal(err)
		}
		connect(tor, seeder)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		got, err := readAtCtx(ctx, fileByPath(t, tor, "sub/b.bin"), 256<<10, 64<<10)
		if err == nil && !bytes.Equal(got, want) {
			t.Fatal("served wrong data")
		}
		if err != nil {
			t.Logf("read error (acceptable): %v", err)
		}
	})

	t.Run("deleted after add, peer available", func(t *testing.T) {
		seeder, _ := addSeeder(t, fx, nil)
		dl := t.TempDir()
		copyTree(t, filepath.Join(fx.root, fx.name), filepath.Join(dl, fx.name))
		leecher := newTestEngine(t, dl, nil)
		tor, err := leecher.Add(context.Background(), fx.torrent, fx.fullBitfield())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(dl, fx.name)); err != nil {
			t.Fatal(err)
		}
		connect(tor, seeder)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		got, err := readAtCtx(ctx, fileByPath(t, tor, "sub/b.bin"), 256<<10, 64<<10)
		if err == nil && !bytes.Equal(got, want) {
			t.Fatal("served wrong data")
		}
		if err != nil {
			t.Logf("read error (acceptable): %v", err)
		}
	})

	t.Run("deleted after add, no peers", func(t *testing.T) {
		dl := t.TempDir()
		copyTree(t, filepath.Join(fx.root, fx.name), filepath.Join(dl, fx.name))
		e := newTestEngine(t, dl, nil)
		tor, err := e.Add(context.Background(), fx.torrent, fx.fullBitfield())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(dl, fx.name)); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		start := time.Now()
		got, err := readAtCtx(ctx, fileByPath(t, tor, "sub/b.bin"), 256<<10, 64<<10)
		if err == nil && !bytes.Equal(got, want) {
			t.Fatal("served wrong data")
		}
		if err == nil {
			t.Fatal("read succeeded with no data and no peers")
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("read hung")
		}
		t.Logf("read error after %v: %v", time.Since(start), err)
	})
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDropAndReAdd(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	e := newTestEngine(t, fx.root, nil)
	tor, err := e.Add(context.Background(), fx.torrent, fx.fullBitfield())
	if err != nil {
		t.Fatal(err)
	}
	hash := tor.InfoHash()
	e.Drop(hash)
	if _, ok := e.Get(hash); ok {
		t.Fatal("still present after Drop")
	}
	if len(e.List()) != 0 {
		t.Fatal("List not empty")
	}
	e.Drop(hash) // no-op
	// Re-added with an empty bitfield it must not inherit the old bits.
	tor2, err := e.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tor2 == tor {
		t.Fatal("got the dropped torrent back")
	}
	if tor2.BytesCompleted() != 0 {
		t.Fatalf("re-added torrent inherited %d bytes", tor2.BytesCompleted())
	}
}

// The cleanup job asks whether a torrent is being streamed: every open
// reader of any of its files counts until it is closed (once).
func TestOpenReaders(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	e, tor := addSeeder(t, fx, nil)
	hash := tor.InfoHash()
	if n := tor.OpenReaders(); n != 0 || e.InUse(hash) {
		t.Fatalf("fresh torrent: %d readers, in use %v", n, e.InUse(hash))
	}

	r1 := fileByPath(t, tor, "a.bin").NewReader(context.Background())
	r2 := fileByPath(t, tor, "sub/b.bin").NewReader(context.Background())
	if n := tor.OpenReaders(); n != 2 || !e.InUse(hash) {
		t.Fatalf("two readers open: %d readers, in use %v", n, e.InUse(hash))
	}
	buf := make([]byte, 10)
	if _, err := io.ReadFull(r1, buf); err != nil || !bytes.Equal(buf, fx.files["a.bin"][:10]) {
		t.Fatalf("read through counted reader: %v", err)
	}

	_ = r1.Close()
	_ = r1.Close() // a second Close must not count twice
	if n := tor.OpenReaders(); n != 1 || !e.InUse(hash) {
		t.Fatalf("one reader open: %d readers, in use %v", n, e.InUse(hash))
	}
	_ = r2.Close()
	if n := tor.OpenReaders(); n != 0 || e.InUse(hash) {
		t.Fatalf("all closed: %d readers, in use %v", n, e.InUse(hash))
	}
	if e.InUse("0000000000000000000000000000000000000000") {
		t.Fatal("unknown torrent in use")
	}
}

func TestAddInvalidTorrent(t *testing.T) {
	e := newTestEngine(t, t.TempDir(), nil)
	if _, err := e.Add(context.Background(), []byte("not bencode"), nil); err == nil {
		t.Fatal("want error")
	}
}

func TestCloseFlushesBitfield(t *testing.T) {
	fx := makeFixture(t, 32<<10, map[string]int{"a.bin": 100 << 10, "sub/b.bin": 1 << 20})
	seeder, _ := addSeeder(t, fx, nil)
	var rec bfRecorder
	leecher := newTestEngine(t, t.TempDir(), func(c *Config) {
		c.OnBitfield = rec.record
		c.PreloadFile = 2
		c.PreloadTorrent = 2
	})
	tor, err := leecher.Add(context.Background(), fx.torrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	connect(tor, seeder)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := fileByPath(t, tor, "sub/b.bin")
	if _, err := readAtCtx(ctx, f, 0, int(f.Length())); err != nil {
		t.Fatal(err)
	}
	want := tor.BytesCompleted()
	if err := leecher.Close(); err != nil {
		t.Fatal(err)
	}
	got := rec.last().Count() * (32 << 10)
	if int64(got) < want-(32<<10) {
		t.Fatalf("final flush has %d bytes of pieces, completed %d", got, want)
	}
	if err := leecher.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestBitfieldWriterDebounce(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	w := newBitfieldWriter(500*time.Millisecond, func(h string, bf Bitfield) {
		mu.Lock()
		calls = append(calls, h+":"+string(rune('0'+bf.Count())))
		mu.Unlock()
	})
	snapshot := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
	w.notify("a", Bitfield{0x80})
	time.Sleep(50 * time.Millisecond)
	if got := snapshot(); len(got) != 1 || got[0] != "a:1" {
		t.Fatalf("leading write: %v", got)
	}
	w.notify("a", Bitfield{0xC0})
	w.notify("a", Bitfield{0xE0})
	w.notify("b", Bitfield{0x80})
	time.Sleep(50 * time.Millisecond)
	if got := snapshot(); len(got) != 2 || got[1] != "b:1" {
		t.Fatalf("a must be debounced, b not: %v", got)
	}
	time.Sleep(600 * time.Millisecond)
	if got := snapshot(); len(got) != 3 || got[2] != "a:3" {
		t.Fatalf("trailing write with latest value: %v", got)
	}
	w.notify("a", Bitfield{0xF0})
	w.notify("c", Bitfield{0x80})
	w.notify("c", Bitfield{0xC0})
	w.close()
	got := snapshot()
	lastOf := map[string]string{}
	for _, c := range got {
		lastOf[c[:1]] = c
	}
	if lastOf["a"] != "a:4" || lastOf["c"] != "c:2" {
		t.Fatalf("close must flush latest values: %v", got)
	}
	n := len(got)
	w.notify("a", Bitfield{0xFF})
	time.Sleep(20 * time.Millisecond)
	if len(snapshot()) != n {
		t.Fatal("write after close")
	}
	w.close() // idempotent
}

func TestBitfieldWriterFlushAndForget(t *testing.T) {
	var mu sync.Mutex
	var calls []int
	w := newBitfieldWriter(time.Hour, func(_ string, bf Bitfield) {
		mu.Lock()
		calls = append(calls, bf.Count())
		mu.Unlock()
	})
	defer w.close()
	w.notify("a", Bitfield{0x80})
	time.Sleep(30 * time.Millisecond) // leading write
	w.notify("a", Bitfield{0xC0})
	w.flush("a")
	mu.Lock()
	if len(calls) != 2 || calls[1] != 2 {
		t.Fatalf("flush: %v", calls)
	}
	mu.Unlock()
	w.notify("a", Bitfield{0xE0})
	w.forget("a")
	w.close()
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("forgotten write still flushed: %v", calls)
	}
}

func TestSizedBitfield(t *testing.T) {
	// 10 pieces: padded WebTorrent buffer with junk past the last piece.
	got := sizedBitfield(Bitfield{0xFF, 0xFF, 0xFF, 0}, 10)
	if len(got) != 2 || got[0] != 0xFF || got[1] != 0xC0 {
		t.Fatalf("got %x", []byte(got))
	}
	if got := sizedBitfield(nil, 10); len(got) != 2 || got.Count() != 0 {
		t.Fatalf("empty: %x", []byte(got))
	}
	if got := sizedBitfield(Bitfield{0x80}, 16); len(got) != 2 || !got.Get(0) {
		t.Fatalf("short: %x", []byte(got))
	}
}

// announceKey mirrors anacrolix's named string types logged as attributes.
type announceKey string

func TestLogRedaction(t *testing.T) {
	const passkey = "0123456789abcdef0123456789abcdef"
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log := slog.New(h)
	const u = "https://tracker.example/announce.php?passkey=SECRET"
	const nc = "http://t.ncore.sh:2710/" + passkey + "/announce"
	log.Info("dropped " + u)
	log.Warn("failed announce to "+u, "url", u, "err", errors.New(`Get "`+u+`": EOF`))
	log.With("tracker", u).WithGroup("g").Error("x", "nested", slog.GroupValue(slog.String("u", u)))
	// nCore: the passkey is in the path.
	log.With("url", announceKey(nc)).Warn("announcing to "+nc+" failed",
		"plain", nc,
		"err", errors.New(`Get "`+nc+`?info_hash=x": EOF`))
	log.Warn("other schemes",
		"udp", "udp://tracker.example:6969/"+passkey+"/announce",
		"ws", "ws://tracker.example/"+passkey,
		"wss", "wss://user:"+passkey+"@tracker.example:443/announce",
		"v6", "udp://[::1]:6969/"+passkey)
	out := buf.String()
	for _, leak := range []string{"SECRET", passkey, "%5D"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q: %s", leak, out)
		}
	}
	if strings.Contains(out, "dropped") {
		t.Fatalf("below Warn must be dropped: %s", out)
	}
	for _, want := range []string{
		`msg="failed announce to https://tracker.example"`,
		"msg=\"announcing to http://t.ncore.sh:2710 failed\"",
		"url=http://t.ncore.sh:2710 ",
		"plain=http://t.ncore.sh:2710 ",
		`err="Get \"http://t.ncore.sh:2710\": EOF"`,
		"udp=udp://tracker.example:6969 ",
		"ws=ws://tracker.example ",
		"wss=wss://tracker.example:443 ",
		"v6=udp://[::1]:6969",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRedactURLsBoundaries(t *testing.T) {
	cases := map[string]string{
		"[http://h.example/a/b]":                       "[http://h.example]",
		"(see https://h.example:8080/x?y=1), next":     "(see https://h.example:8080), next",
		`peer "udp://h.example:1/k".`:                  `peer "udp://h.example:1".`,
		"urls http://a.example/k1,http://b.example/k2": "urls http://a.example", // a comma inside a URL is kept in its (dropped) tail
		"HTTP://H.example/K":                           "HTTP://H.example",
		"no url here":                                  "no url here",
	}
	for in, want := range cases {
		if got := redactURLs(in); got != want {
			t.Errorf("redactURLs(%q) = %q, want %q", in, got, want)
		}
	}
}
