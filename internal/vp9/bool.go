// Package vp9 decodes VP9 video of profile 0 (8 bits, 4:2:0). It is written
// from the VP9 bitstream specification ("VP9 Bitstream & Decoding Process
// Specification", version 0.7, 2017), whose sections the comments name, and
// its tables were converted from the text of that document.
//
// The format leaves no arithmetic open: every decoder gives the same
// samples, so the tests compare whole pictures exactly, with the checksums
// published for the format's test vectors and with ffmpeg's decoder.
package vp9

import (
	"errors"
	"math/bits"
)

var errShort = errors.New("vp9: frame is cut short")

// bitReader reads the uncompressed header, a bit at a time from the top of
// each byte (section 9.1). Past the end of the data it reads zeros and
// remembers that it did.
type bitReader struct {
	data []byte
	pos  int // in bits
	over bool
}

func (r *bitReader) bit() int {
	i := r.pos >> 3
	if i >= len(r.data) {
		r.over = true
		return 0
	}
	b := int(r.data[i]>>(7-r.pos&7)) & 1
	r.pos++
	return b
}

func (r *bitReader) flag() bool { return r.bit() == 1 }

// f reads an unsigned number of n bits.
func (r *bitReader) f(n int) int {
	v := 0
	for ; n > 0; n-- {
		v = v<<1 | r.bit()
	}
	return v
}

// s reads a magnitude of n bits and then its sign.
func (r *bitReader) s(n int) int {
	v := r.f(n)
	if r.flag() {
		return -v
	}
	return v
}

// boolDecoder reads the booleans of the compressed header or of a tile
// (section 9.2). value holds the bits of the stream that come next, from
// the top of the word down; the specification's BoolValue is the top byte
// of them. Past the end of the data the stream goes on as zeros.
type boolDecoder struct {
	data  []byte
	pos   int
	value uint64
	rng   uint32 // 128..255 before every read
	n     int    // bits in value that have been read from the data
}

// init starts the decoder on data and reads the marker every partition
// begins with, which must be zero.
func (d *boolDecoder) init(data []byte) error {
	if len(data) == 0 {
		return errShort
	}
	*d = boolDecoder{data: data, rng: 255}
	if d.bool(128) != 0 {
		return errors.New("vp9: a partition does not start with its marker")
	}
	return nil
}

func (d *boolDecoder) fill() {
	for d.n <= 56 {
		if d.pos < len(d.data) {
			d.value |= uint64(d.data[d.pos]) << (56 - d.n)
			d.pos++
		}
		d.n += 8
	}
}

// bool reads a boolean that is zero with probability prob/256.
func (d *boolDecoder) bool(prob uint8) int {
	if d.n < 8 {
		d.fill()
	}
	split := 1 + (d.rng-1)*uint32(prob)>>8
	big := uint64(split) << 56
	bit := 0
	if d.value >= big {
		d.value -= big
		d.rng -= split
		bit = 1
	} else {
		d.rng = split
	}
	if d.rng < 128 {
		shift := bits.LeadingZeros8(uint8(d.rng))
		d.rng <<= shift
		d.value <<= shift
		d.n -= shift
	}
	return bit
}

// literal reads an unsigned number of n bits, the highest first.
func (d *boolDecoder) literal(n int) int {
	v := 0
	for ; n > 0; n-- {
		v = v<<1 | d.bool(128)
	}
	return v
}

// tree reads a value coded with a tree (section 9.3.3): t holds two entries
// for each node, the next node for a zero and for a one, and a value as an
// entry that is zero or negative; p is the probability of a zero at each
// node.
func (d *boolDecoder) tree(t []int8, p []uint8) int {
	i := 0
	for {
		i = int(t[i+d.bool(p[i>>1])])
		if i <= 0 {
			return -i
		}
	}
}
