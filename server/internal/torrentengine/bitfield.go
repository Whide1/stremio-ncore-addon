// Package torrentengine wraps anacrolix/torrent for the addon server.
package torrentengine

import "math/bits"

// Bitfield is WebTorrent's `bitfield` package layout: the bit for piece i is
// byte i>>3 with mask 0x80>>(i&7).
type Bitfield []byte

// NewBitfield returns an all-clear bitfield with room for pieces pieces.
func NewBitfield(pieces int) Bitfield {
	if pieces < 0 {
		pieces = 0
	}
	return make(Bitfield, (pieces+7)/8)
}

// Get reports bit i; out-of-range indexes are false.
func (b Bitfield) Get(i int) bool {
	if i < 0 || i>>3 >= len(b) {
		return false
	}
	return b[i>>3]&(0x80>>(uint(i)&7)) != 0
}

// Set sets or clears bit i, growing the field when setting beyond its end.
func (b *Bitfield) Set(i int, v bool) {
	if i < 0 {
		return
	}
	if i>>3 >= len(*b) {
		if !v {
			return
		}
		grown := make(Bitfield, i>>3+1)
		copy(grown, *b)
		*b = grown
	}
	mask := byte(0x80 >> (uint(i) & 7))
	if v {
		(*b)[i>>3] |= mask
	} else {
		(*b)[i>>3] &^= mask
	}
}

// Count returns the number of set bits.
func (b Bitfield) Count() int {
	n := 0
	for _, x := range b {
		n += bits.OnesCount8(x)
	}
	return n
}
