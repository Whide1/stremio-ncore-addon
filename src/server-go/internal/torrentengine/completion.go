package torrentengine

import (
	"sync"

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

// Load seeds the state of a torrent before it is added. It does not call onChange.
func (c *Completion) Load(infoHash string, bf Bitfield) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fields[infoHash] = append(Bitfield(nil), bf...)
}

// Get implements storage.PieceCompletionGetSetter. The state is always known;
// unknown torrents and pieces are reported incomplete.
func (c *Completion) Get(pk metainfo.PieceKey) (storage.Completion, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return storage.Completion{Ok: true, Complete: c.fields[pk.InfoHash.HexString()].Get(pk.Index)}, nil
}

// Set implements storage.PieceCompletionGetSetter. None (state unknown) is
// stored as not complete.
func (c *Completion) Set(pk metainfo.PieceKey, complete g.Option[bool]) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	hash := pk.InfoHash.HexString()
	bf := c.fields[hash]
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
