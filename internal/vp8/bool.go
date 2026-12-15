// Package vp8 decodes VP8 video. It is written from RFC 6386, "VP8 Data
// Format and Decoding Guide", and adapted from the reference decoder printed
// in its section 20 (BSD 3-Clause, see NOTICE), which the RFC says defines
// the format. In two places it does what the text of the RFC says and that
// decoder does not; a comment at each says why (Decoder.header, modes).
//
// The format leaves no arithmetic open: every decoder gives the same
// samples, so the tests compare whole pictures exactly, with the checksums
// published for the format's test vectors and with ffmpeg's decoder.
package vp8

import "math/bits"

// boolDecoder reads the booleans of one partition (RFC 6386 section 7). It
// is the reference's decoder with its window widened: value holds the bits
// of the stream that come next, from the top of the word down, and what
// the reference compares with its split is the top byte of them. Past the
// end of the data the stream goes on as zeros, as in the reference.
type boolDecoder struct {
	data  []byte
	pos   int
	value uint64
	rng   uint32 // 128..255 before every read
	n     int    // bits in value that have been read from the data
}

func (d *boolDecoder) init(data []byte) {
	*d = boolDecoder{data: data, rng: 255}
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

func (d *boolDecoder) flag() bool { return d.bool(128) == 1 }

// literal reads an unsigned number of n bits, the highest first.
func (d *boolDecoder) literal(n int) int {
	v := 0
	for ; n > 0; n-- {
		v = v<<1 | d.bool(128)
	}
	return v
}

// signed reads a magnitude of n bits and then its sign.
func (d *boolDecoder) signed(n int) int {
	v := d.literal(n)
	if d.flag() {
		return -v
	}
	return v
}

// optional reads a flag and, when it is set, a signed number of n bits; the
// number is zero otherwise.
func (d *boolDecoder) optional(n int) int {
	if d.flag() {
		return d.signed(n)
	}
	return 0
}

// tree reads a value coded with a tree (RFC 6386 section 8.1): t holds two
// entries for each node, the next node for a zero and for a one, and a
// value as an entry that is zero or negative; p is the probability of a
// zero at each node.
func (d *boolDecoder) tree(t []int8, p []uint8) int {
	i := 0
	for {
		i = int(t[i+d.bool(p[i>>1])])
		if i <= 0 {
			return -i
		}
	}
}
