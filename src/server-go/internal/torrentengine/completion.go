package torrentengine

import (
	"sync"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

var _ storage.PieceCompletion = (*Completion)(nil)

// Completion is an in-memory storage.PieceCompletion keeping one Bitfield per
// info hash (lowercase hex), reporting changes so they can be persisted in
// the torrents.bitfield column.
type Completion struct {
	mu       sync.Mutex
	fields   map[string]Bitfield
	onChange func(infoHash string, bf Bitfield)
}

// NewCompletion returns a Completion. onChange (may be nil) receives a copy of
// the bitfield after every Set that changes a bit. It is called with the
// internal lock held, so calls are ordered; it must not call back into c.
func NewCompletion(onChange func(infoHash string, bf Bitfield)) *Completion {
	return &Completion{fields: map[string]Bitfield{}, onChange: onChange}
}

// Load seeds the state of a torrent before it is added (bf may be empty). Only
// loaded torrents record changes. It does not call onChange.
func (c *Completion) Load(infoHash string, bf Bitfield) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fields[infoHash] = append(Bitfield(nil), bf...)
}

// Unload forgets a torrent's state, so a torrent added again later starts from
// the bitfield given then rather than inheriting stale bits. It does not call
// onChange.
func (c *Completion) Unload(infoHash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.fields, infoHash)
}

// Get implements storage.PieceCompletionGetSetter. The state is always known;
// unknown torrents and pieces are reported incomplete.
func (c *Completion) Get(pk metainfo.PieceKey) (storage.Completion, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return storage.Completion{Ok: true, Complete: c.fields[pk.InfoHash.HexString()].Get(pk.Index)}, nil
}

// Set implements storage.PieceCompletionGetSetter. None (state unknown) is
// stored as not complete. Sets for a torrent that is not loaded (never
// Loaded, or Unloaded, such as a piece finishing while it is dropped) are
// ignored, so they neither report a partial bitfield nor leave state behind.
func (c *Completion) Set(pk metainfo.PieceKey, complete g.Option[bool]) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	hash := pk.InfoHash.HexString()
	bf, loaded := c.fields[hash]
	if !loaded {
		return nil
	}
	v := complete.Ok && complete.Value
	if bf.Get(pk.Index) == v {
		return nil
	}
	bf.Set(pk.Index, v)
	c.fields[hash] = bf
	if c.onChange != nil {
		c.onChange(hash, append(Bitfield(nil), bf...))
	}
	return nil
}

// Close implements storage.PieceCompletion.
func (c *Completion) Close() error { return nil }

// bitfieldWriter persists bitfields off Completion's lock. notify only records
// the latest bitfield per info hash and wakes the writer goroutine, which
// calls write at most once per interval per torrent: the first change is
// written at once, later ones when the interval since the last write has
// passed, always with the latest value. All write calls are serialized.
type bitfieldWriter struct {
	interval time.Duration
	write    func(infoHash string, bf Bitfield)

	mu      sync.Mutex
	pending map[string]Bitfield
	closed  bool

	// callMu serializes write calls and guards last.
	callMu sync.Mutex
	last   map[string]time.Time

	wake      chan struct{}
	done      chan struct{}
	stopped   chan struct{}
	closeOnce sync.Once
}

func newBitfieldWriter(interval time.Duration, write func(string, Bitfield)) *bitfieldWriter {
	w := &bitfieldWriter{
		interval: interval,
		write:    write,
		pending:  map[string]Bitfield{},
		last:     map[string]time.Time{},
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
		stopped:  make(chan struct{}),
	}
	go w.run()
	return w
}

// notify records bf (which the caller hands over) as the latest state of
// infoHash. It never blocks on I/O, so it is safe under Completion's lock.
func (w *bitfieldWriter) notify(infoHash string, bf Bitfield) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.pending[infoHash] = bf
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *bitfieldWriter) run() {
	defer close(w.stopped)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-w.wake:
		case <-timer.C:
		case <-w.done:
			return
		}
		if next := w.writeDue(time.Now()); !next.IsZero() {
			timer.Reset(time.Until(next))
		}
	}
}

// writeDue writes every pending bitfield whose interval has passed and returns
// when the next one is due (zero if none is pending).
func (w *bitfieldWriter) writeDue(now time.Time) (next time.Time) {
	w.callMu.Lock()
	defer w.callMu.Unlock()
	type item struct {
		hash string
		bf   Bitfield
	}
	var due []item
	w.mu.Lock()
	for h, bf := range w.pending {
		at := w.last[h].Add(w.interval)
		if !now.Before(at) {
			due = append(due, item{h, bf})
			delete(w.pending, h)
		} else if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	w.mu.Unlock()
	for _, it := range due {
		w.write(it.hash, it.bf)
		w.last[it.hash] = time.Now()
	}
	return next
}

// flush writes infoHash's pending bitfield now, if there is one.
func (w *bitfieldWriter) flush(infoHash string) {
	w.callMu.Lock()
	defer w.callMu.Unlock()
	w.mu.Lock()
	bf, ok := w.pending[infoHash]
	delete(w.pending, infoHash)
	w.mu.Unlock()
	if ok {
		w.write(infoHash, bf)
		w.last[infoHash] = time.Now()
	}
}

// forget drops infoHash's pending bitfield and debounce state.
func (w *bitfieldWriter) forget(infoHash string) {
	w.callMu.Lock()
	defer w.callMu.Unlock()
	w.mu.Lock()
	delete(w.pending, infoHash)
	w.mu.Unlock()
	delete(w.last, infoHash)
}

// close stops the goroutine and writes everything still pending. Later
// notifications are ignored.
func (w *bitfieldWriter) close() {
	w.closeOnce.Do(func() {
		close(w.done)
		<-w.stopped
		w.callMu.Lock()
		defer w.callMu.Unlock()
		w.mu.Lock()
		w.closed = true
		pending := w.pending
		w.pending = map[string]Bitfield{}
		w.mu.Unlock()
		for h, bf := range pending {
			w.write(h, bf)
		}
	})
}
