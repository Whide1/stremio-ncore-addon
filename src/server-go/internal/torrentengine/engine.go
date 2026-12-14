package torrentengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

const (
	// bitfieldDebounce is the minimum time between two OnBitfield calls for
	// the same torrent.
	bitfieldDebounce = 2 * time.Second
	// defaultReadahead is how far ahead of a File reader's position pieces
	// are prioritized.
	defaultReadahead = 8 << 20
)

// Config configures an Engine.
type Config struct {
	// DownloadsDir holds the data in WebTorrent's layout:
	// <DownloadsDir>/<torrent name>/<file path> for multi-file torrents and
	// <DownloadsDir>/<file name> for single-file ones.
	DownloadsDir string
	// ListenPort is the BitTorrent port (TCP, and UDP for uTP); 0 picks one.
	ListenPort int
	// UTP enables uTP connections.
	UTP bool
	// PreloadTorrent and PreloadFile are the progress thresholds (0-1) at
	// which a whole torrent, or a whole file, is downloaded without being
	// read. A value above 1 disables the rule; 0 downloads at once, like TS.
	PreloadTorrent, PreloadFile float64
	// OnBitfield receives a torrent's piece bitfield after it changed, at
	// most once per 2 s per torrent, plus a final call on Drop and Close for
	// changes not yet reported. It is never called concurrently. It may be nil.
	OnBitfield func(infoHash string, bf Bitfield)
	// Logger receives anacrolix logs (Warn and above, URLs redacted).
	// Defaults to slog.Default().
	Logger *slog.Logger

	// The fields below are for tests, which run engines on loopback only.
	// Production leaves them false: DHT and trackers stay on (private
	// torrents carry private=1, which anacrolix honours).

	// NoDHT disables the DHT.
	NoDHT bool
	// DisableTrackers disables announcing to trackers.
	DisableTrackers bool
	// NoPortForwarding disables UPnP/NAT-PMP port mapping.
	NoPortForwarding bool
	// DisableIPv6 disables IPv6 listening and connections.
	DisableIPv6 bool
}

// Engine is the process's torrent client.
type Engine struct {
	cfg        Config
	client     *torrent.Client
	completion *Completion
	writer     *bitfieldWriter
	readahead  int64

	addMu    sync.Mutex // serializes Add and Drop
	mu       sync.Mutex
	torrents map[string]*Torrent

	closing   chan struct{}
	wg        sync.WaitGroup // preload watchers
	closeOnce sync.Once
	closeErr  error
}

// New starts an Engine.
func New(cfg Config) (*Engine, error) {
	base := cfg.Logger
	if base == nil {
		base = slog.Default()
	}
	logger := slog.New(newRedactingHandler(base.Handler()))
	onBitfield := cfg.OnBitfield
	if onBitfield == nil {
		onBitfield = func(string, Bitfield) {}
	}
	e := &Engine{
		cfg:       cfg,
		readahead: defaultReadahead,
		torrents:  map[string]*Torrent{},
		closing:   make(chan struct{}),
	}
	e.writer = newBitfieldWriter(bitfieldDebounce, onBitfield)
	e.completion = NewCompletion(e.writer.notify)

	cc := torrent.NewDefaultClientConfig()
	cc.Seed = true
	cc.DisableUTP = !cfg.UTP
	cc.ListenPort = cfg.ListenPort
	cc.DataDir = cfg.DownloadsDir
	cc.Slogger = logger
	cc.NoDHT = cfg.NoDHT
	cc.DisableTrackers = cfg.DisableTrackers
	cc.NoDefaultPortForwarding = cfg.NoPortForwarding
	cc.DisableIPv6 = cfg.DisableIPv6
	cc.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   cfg.DownloadsDir,
		PieceCompletion: e.completion,
		UsePartFiles:    g.Some(false),
		DisableMmap:     true,
		Logger:          logger,
	})
	cl, err := torrent.NewClient(cc)
	if err != nil {
		e.writer.close()
		return nil, fmt.Errorf("starting torrent client: %w", err)
	}
	e.client = cl
	return e, nil
}

// Add adds a torrent from its .torrent file, with bf as the pieces already
// verified (empty for none). Nothing is downloaded until something reads or
// the preload thresholds are reached. Adding an info hash already present
// returns the existing torrent and ignores bf.
func (e *Engine) Add(ctx context.Context, torrentFile []byte, bf Bitfield) (*Torrent, error) {
	mi, err := metainfo.Load(bytes.NewReader(torrentFile))
	if err != nil {
		return nil, fmt.Errorf("parsing torrent file: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return nil, fmt.Errorf("parsing torrent info: %w", err)
	}
	hash := mi.HashInfoBytes().HexString()

	e.addMu.Lock()
	defer e.addMu.Unlock()
	select {
	case <-e.closing:
		return nil, errors.New("torrent engine closed")
	default:
	}
	if t, ok := e.Get(hash); ok {
		return t, nil
	}
	e.completion.Load(hash, sizedBitfield(bf, info.NumPieces()))
	tt, err := e.client.AddTorrent(mi)
	if err != nil {
		e.completion.Unload(hash)
		return nil, fmt.Errorf("adding torrent %s: %w", hash, err)
	}
	select {
	case <-tt.GotInfo():
	case <-ctx.Done():
		tt.Drop()
		e.completion.Unload(hash)
		e.writer.forget(hash)
		return nil, ctx.Err()
	}
	t := &Torrent{e: e, t: tt, hash: hash, stop: make(chan struct{}), stopped: make(chan struct{})}
	for _, f := range tt.Files() {
		if strings.Contains(f.FileInfo().Attr, "p") { // BEP 47 padding
			continue
		}
		t.files = append(t.files, File{e: e, t: t, f: f})
	}
	e.mu.Lock()
	e.torrents[hash] = t
	e.mu.Unlock()
	e.wg.Add(1)
	go e.watchPreload(t)
	return t, nil
}

// Get returns the torrent with the given lowercase hex info hash.
func (e *Engine) Get(infoHash string) (*Torrent, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.torrents[infoHash]
	return t, ok
}

// List returns every torrent in the engine.
func (e *Engine) List() []*Torrent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*Torrent, 0, len(e.torrents))
	for _, t := range e.torrents {
		out = append(out, t)
	}
	return out
}

// Drop removes a torrent from the engine (its data stays on disk). Changes to
// its bitfield not yet reported are passed to OnBitfield before Drop returns.
func (e *Engine) Drop(infoHash string) {
	e.addMu.Lock()
	defer e.addMu.Unlock()
	e.mu.Lock()
	t, ok := e.torrents[infoHash]
	delete(e.torrents, infoHash)
	e.mu.Unlock()
	if !ok {
		return
	}
	close(t.stop)
	<-t.stopped
	t.t.Drop()
	e.writer.flush(infoHash)
	e.completion.Unload(infoHash)
	e.writer.forget(infoHash)
}

// Close stops the engine: watchers end, the client closes and pending
// bitfields are flushed to OnBitfield. Later calls return the first result.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.addMu.Lock()
		close(e.closing)
		e.addMu.Unlock()
		e.wg.Wait()
		e.closeErr = errors.Join(e.client.Close()...)
		e.writer.close()
	})
	return e.closeErr
}

// Torrent is a torrent in the engine.
type Torrent struct {
	e       *Engine
	t       *torrent.Torrent
	hash    string
	files   []File
	stop    chan struct{} // closed by Drop
	stopped chan struct{} // closed when the preload watcher returns
	readers atomic.Int64  // File readers not yet closed
}

// OpenReaders is how many readers of the torrent's files are open: it is
// being streamed while this is above 0.
func (t *Torrent) OpenReaders() int { return int(t.readers.Load()) }

// InUse reports whether the torrent with the given lowercase hex info hash is
// in the engine with open readers.
func (e *Engine) InUse(infoHash string) bool {
	t, ok := e.Get(infoHash)
	return ok && t.OpenReaders() > 0
}

// InfoHash is the lowercase hex v1 info hash.
func (t *Torrent) InfoHash() string { return t.hash }

// Name is the torrent's name from its info dictionary.
func (t *Torrent) Name() string { return t.t.Info().BestName() }

// Length is the total size of the torrent's files.
func (t *Torrent) Length() int64 { return t.t.Length() }

// BytesCompleted is how many bytes are on disk: the verified pieces plus the
// written (dirty) chunks of pieces not yet verified. It can go down when a
// piece fails its hash check.
func (t *Torrent) BytesCompleted() int64 { return t.t.BytesCompleted() }

// Progress is BytesCompleted / Length, 0-1; like BytesCompleted it counts
// unverified chunks.
func (t *Torrent) Progress() float64 {
	return progress(t.t.BytesCompleted(), t.t.Length())
}

// Files lists the torrent's files (padding files excluded).
func (t *Torrent) Files() []File { return t.files }

// File is a file of a Torrent.
type File struct {
	e *Engine
	t *Torrent
	f *torrent.File
}

// Name is the file's base name.
func (f File) Name() string { return path.Base(f.f.Path()) }

// Path is the file's path including the torrent name for multi-file torrents
// ("<name>/<dir>/<file>"), and the name itself for single-file ones, joined
// with '/', like torrentfile.File.Path.
func (f File) Path() string { return f.f.Path() }

// Length is the file's size.
func (f File) Length() int64 { return f.f.Length() }

// BytesCompleted is how many bytes of the file are on disk: verified pieces
// plus the written (dirty) chunks of pieces not yet verified.
func (f File) BytesCompleted() int64 { return f.f.BytesCompleted() }

// Progress is BytesCompleted / Length, 0-1 (1 for empty files); it counts
// unverified chunks.
func (f File) Progress() float64 { return progress(f.f.BytesCompleted(), f.f.Length()) }

// NewReader returns a reader of the file's data. Reads block until the data
// is downloaded, or fail when ctx is done. While it is open the pieces at and
// ahead of its position are prioritized, and the torrent counts it in
// OpenReaders. Close it when done.
func (f File) NewReader(ctx context.Context) io.ReadSeekCloser {
	r := f.f.NewReader()
	r.SetContext(ctx)
	r.SetResponsive()
	r.SetReadahead(f.e.readahead)
	f.t.readers.Add(1)
	return &countedReader{Reader: r, t: f.t}
}

// countedReader leaves its torrent's OpenReaders on its first Close.
type countedReader struct {
	torrent.Reader
	t    *Torrent
	once sync.Once
}

func (r *countedReader) Close() error {
	r.once.Do(func() { r.t.readers.Add(-1) })
	return r.Reader.Close()
}

// sizedBitfield returns a copy of bf exactly ceil(pieces/8) bytes long, the
// length the torrents.bitfield column holds. WebTorrent may have stored a
// longer (padded) buffer; bits past the last piece carry no meaning.
func sizedBitfield(bf Bitfield, pieces int) Bitfield {
	out := NewBitfield(pieces)
	copy(out, bf)
	if rem := pieces & 7; rem != 0 && len(out) > 0 {
		out[len(out)-1] &= byte(0xFF << (8 - rem))
	}
	return out
}

func progress(done, total int64) float64 {
	if total <= 0 {
		return 1
	}
	return float64(done) / float64(total)
}
