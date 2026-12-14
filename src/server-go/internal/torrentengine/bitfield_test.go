package torrentengine

import (
	"bytes"
	"sync"
	"testing"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
)

func TestBitfieldLayout(t *testing.T) {
	bf := NewBitfield(16)
	for _, i := range []int{0, 7, 8, 15} {
		bf.Set(i, true)
	}
	if !bytes.Equal(bf, []byte{0x81, 0x81}) {
		t.Fatalf("got %x", []byte(bf))
	}
	if got := len(NewBitfield(9)); got != 2 {
		t.Fatalf("NewBitfield(9) len = %d", got)
	}
	if bf.Count() != 4 {
		t.Fatalf("count = %d", bf.Count())
	}
	bf.Set(0, false)
	if bf.Get(0) || bf.Count() != 3 {
		t.Fatalf("clear failed: %x", []byte(bf))
	}
	if bf.Get(-1) || bf.Get(100) {
		t.Fatal("out of range must be false")
	}
	bf.Set(40, true)
	if len(bf) != 6 || !bf.Get(40) {
		t.Fatalf("grow failed: %x", []byte(bf))
	}
}

func TestBitfieldFromWebTorrentBytes(t *testing.T) {
	bf := Bitfield{0xA0}
	if !bf.Get(0) || bf.Get(1) || !bf.Get(2) || bf.Get(3) {
		t.Fatalf("bad bits for %x", []byte(bf))
	}
}

func key(h metainfo.Hash, i int) metainfo.PieceKey {
	return metainfo.PieceKey{InfoHash: h, Index: i}
}

func TestCompletionLoadGetSet(t *testing.T) {
	var h metainfo.Hash
	h[0] = 0xab
	hex := h.HexString()
	type call struct {
		hash string
		bf   Bitfield
	}
	var calls []call
	c := NewCompletion(func(infoHash string, bf Bitfield) {
		calls = append(calls, call{infoHash, bf})
	})
	var _ interface{ Close() error } = c

	if got, err := c.Get(key(h, 3)); err != nil || !got.Ok || got.Complete {
		t.Fatalf("unknown: %+v %v", got, err)
	}
	c.Load(hex, Bitfield{0xA0})
	if got, _ := c.Get(key(h, 2)); !got.Ok || !got.Complete {
		t.Fatalf("loaded piece 2: %+v", got)
	}
	if got, _ := c.Get(key(h, 1)); !got.Ok || got.Complete {
		t.Fatalf("loaded piece 1: %+v", got)
	}
	if len(calls) != 0 {
		t.Fatal("Load must not call onChange")
	}
	if err := c.Set(key(h, 1), g.Some(true)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].hash != hex || !bytes.Equal(calls[0].bf, []byte{0xE0}) {
		t.Fatalf("calls = %+v", calls)
	}
	// Returned copy must not alias internal state.
	calls[0].bf[0] = 0
	if got, _ := c.Get(key(h, 1)); !got.Complete {
		t.Fatal("onChange copy aliased state")
	}
	_ = c.Set(key(h, 1), g.Some(true))
	if len(calls) != 1 {
		t.Fatal("no-op set called onChange")
	}
	_ = c.Set(key(h, 1), g.Some(false))
	if len(calls) != 2 || !bytes.Equal(calls[1].bf, []byte{0xA0}) {
		t.Fatalf("calls = %+v", calls)
	}
	_ = c.Set(key(h, 0), g.None[bool]())
	if len(calls) != 3 || !bytes.Equal(calls[2].bf, []byte{0x20}) {
		t.Fatalf("None must clear: %+v", calls)
	}
	// Load copies its input.
	in := Bitfield{0x80}
	c.Load(hex, in)
	in[0] = 0
	if got, _ := c.Get(key(h, 0)); !got.Complete {
		t.Fatal("Load aliased input")
	}
}

func TestCompletionConcurrent(t *testing.T) {
	var h metainfo.Hash
	var mu sync.Mutex
	n := 0
	c := NewCompletion(func(string, Bitfield) { mu.Lock(); n++; mu.Unlock() })
	c.Load(h.HexString(), nil)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.Set(key(h, i), g.Some(true))
			_, _ = c.Get(key(h, i))
		}()
	}
	wg.Wait()
	for i := 0; i < 100; i++ {
		if got, _ := c.Get(key(h, i)); !got.Complete {
			t.Fatalf("piece %d lost", i)
		}
	}
	if n != 100 {
		t.Fatalf("onChange calls = %d", n)
	}
}

func TestCompletionPaddedWebTorrentBitfield(t *testing.T) {
	var h metainfo.Hash
	h[1] = 0xcd
	// 10 pieces, all verified, in a buffer padded well past ceil(10/8)=2 bytes.
	padded := Bitfield{0xFF, 0xC0, 0, 0, 0, 0, 0, 0}
	c := NewCompletion(nil)
	c.Load(h.HexString(), padded)
	for i := 0; i < 10; i++ {
		if got, _ := c.Get(key(h, i)); !got.Ok || !got.Complete {
			t.Fatalf("piece %d: %+v", i, got)
		}
	}
	for _, i := range []int{10, 15, 63, 64} {
		if got, _ := c.Get(key(h, i)); got.Complete {
			t.Fatalf("pad bit %d read as complete", i)
		}
	}
	if err := c.Set(key(h, 3), g.Some(false)); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get(key(h, 3)); got.Complete {
		t.Fatal("clear on padded field failed")
	}
}

func TestCompletionUnload(t *testing.T) {
	var h metainfo.Hash
	h[2] = 0xef
	c := NewCompletion(nil)
	c.Load(h.HexString(), Bitfield{0xFF})
	c.Unload(h.HexString())
	if got, _ := c.Get(key(h, 0)); !got.Ok || got.Complete {
		t.Fatalf("unloaded torrent still complete: %+v", got)
	}
	c.Unload("unknown") // no-op
}

func TestCompletionSetIgnoresUnloaded(t *testing.T) {
	var h metainfo.Hash
	h[3] = 0x12
	calls := 0
	c := NewCompletion(func(string, Bitfield) { calls++ })
	// Never loaded.
	_ = c.Set(key(h, 0), g.Some(true))
	// Loaded, then unloaded (a piece finishing while the torrent is dropped).
	c.Load(h.HexString(), Bitfield{0x80})
	c.Unload(h.HexString())
	if err := c.Set(key(h, 5), g.Some(true)); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("onChange called %d times for an unloaded hash", calls)
	}
	for _, i := range []int{0, 5} {
		if got, _ := c.Get(key(h, i)); !got.Ok || got.Complete {
			t.Fatalf("piece %d: %+v", i, got)
		}
	}
	if _, ok := c.fields[h.HexString()]; ok {
		t.Fatal("Set recreated state for an unloaded hash")
	}
}
