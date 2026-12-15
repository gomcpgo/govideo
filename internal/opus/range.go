// Package opus decodes Opus audio (RFC 6716, updated by RFC 8251): the SILK
// layer for speech, the CELT layer for music, the two together (hybrid),
// the switches between them, the concealment of frames that are missing,
// and streams of several coupled or single channels.
//
// It is adapted from the reference decoder that RFC 6716 makes normative
// (libopus, release 1.4; BSD 3-Clause, see NOTICE): the entropy decoder and
// the SILK layer are integer arithmetic and decode a stream as the reference
// does, bit for bit; the CELT layer works in float32 as the reference's
// floating-point build does, and agrees with it to the rounding of that
// arithmetic. The tables are the reference's, converted by a script: do not
// edit them by hand.
//
// A packet is not trusted: every read stays inside it, reading past its end
// gives zeros as the reference's entropy decoder does, and what is not a
// valid packet is an error.
package opus

import "math/bits"

// The range decoder (RFC 6716 §4.1). The constants are those of a coder
// that keeps 32 bits of state and takes its input a byte at a time.
const (
	ecSymBits   = 8
	ecCodeBits  = 32
	ecSymMax    = 1<<ecSymBits - 1
	ecCodeTop   = uint32(1) << (ecCodeBits - 1)
	ecCodeBot   = ecCodeTop >> ecSymBits
	ecCodeExtra = (ecCodeBits-2)%ecSymBits + 1
	ecUintBits  = 8
	ecWindow    = 32
	// bitRes is the number of fractional bits in which tellFrac counts.
	bitRes = 3
)

// rangeDecoder reads the symbols of a frame. The range coder's bytes run
// from the start of the frame; raw bits are read from its end, backwards.
type rangeDecoder struct {
	buf       []byte
	endOffs   int    // bytes taken from the end
	endWindow uint32 // raw bits read and not yet used
	nendBits  int
	nbits     int // whole bits used so far, counting from one side or the other
	offs      int
	rng       uint32
	val       uint32
	ext       uint32
	rem       int
	err       bool // a value was read that no encoder writes
}

func (d *rangeDecoder) readByte() int {
	if d.offs < len(d.buf) {
		d.offs++
		return int(d.buf[d.offs-1])
	}
	return 0
}

func (d *rangeDecoder) readByteFromEnd() uint32 {
	if d.endOffs < len(d.buf) {
		d.endOffs++
		return uint32(d.buf[len(d.buf)-d.endOffs])
	}
	return 0
}

func (d *rangeDecoder) normalize() {
	for d.rng <= ecCodeBot {
		d.nbits += ecSymBits
		d.rng <<= ecSymBits
		sym := d.rem
		d.rem = d.readByte()
		sym = (sym<<ecSymBits | d.rem) >> (ecSymBits - ecCodeExtra)
		d.val = ((d.val << ecSymBits) + uint32(ecSymMax&^sym)) & (ecCodeTop - 1)
	}
}

// init starts the decoder on a frame.
func (d *rangeDecoder) init(buf []byte) {
	*d = rangeDecoder{buf: buf}
	d.nbits = ecCodeBits + 1 - ((ecCodeBits-ecCodeExtra)/ecSymBits)*ecSymBits
	d.rng = 1 << ecCodeExtra
	d.rem = d.readByte()
	d.val = d.rng - 1 - uint32(d.rem>>(ecSymBits-ecCodeExtra))
	d.normalize()
}

// decode returns where in a total of ft the next symbol's frequency lies;
// update must follow with the symbol's range.
func (d *rangeDecoder) decode(ft uint32) uint32 {
	d.ext = d.rng / ft
	s := d.val / d.ext
	return ft - min(s+1, ft)
}

// decodeBin is decode for a total of 1<<n.
func (d *rangeDecoder) decodeBin(n uint) uint32 {
	d.ext = d.rng >> n
	s := d.val / d.ext
	return 1<<n - min(s+1, 1<<n)
}

// update takes the symbol whose frequencies are [fl, fh) of ft out of the
// range.
func (d *rangeDecoder) update(fl, fh, ft uint32) {
	s := d.ext * (ft - fh)
	d.val -= s
	if fl > 0 {
		d.rng = d.ext * (fh - fl)
	} else {
		d.rng -= s
	}
	d.normalize()
}

// bitLogp reads a bit that is one with probability 1/(1<<logp).
func (d *rangeDecoder) bitLogp(logp uint) int {
	r, v := d.rng, d.val
	s := r >> logp
	ret := 0
	if v < s {
		ret = 1
		d.rng = s
	} else {
		d.val = v - s
		d.rng = r - s
	}
	d.normalize()
	return ret
}

// icdf reads a symbol from a table of inverse cumulative frequencies out of
// 1<<ftb, which ends with a zero.
func (d *rangeDecoder) icdf(icdf []uint8, ftb uint) int {
	s, v := d.rng, d.val
	r := s >> ftb
	ret := -1
	var t uint32
	for {
		t = s
		ret++
		s = r * uint32(icdf[ret])
		if v >= s {
			break
		}
	}
	d.val = v - s
	d.rng = t - s
	d.normalize()
	return ret
}

// uint reads a number below ft, each value as likely as another; ft is at
// least 2.
func (d *rangeDecoder) uint(ft uint32) uint32 {
	ft--
	ftb := bits.Len32(ft)
	if ftb > ecUintBits {
		ftb -= ecUintBits
		top := ft>>uint(ftb) + 1
		s := d.decode(top)
		d.update(s, s+1, top)
		t := s<<uint(ftb) | d.bits(uint(ftb))
		if t <= ft {
			return t
		}
		d.err = true
		return ft
	}
	ft++
	s := d.decode(ft)
	d.update(s, s+1, ft)
	return s
}

// bits reads n raw bits from the end of the frame, n at most 25.
func (d *rangeDecoder) bits(n uint) uint32 {
	window, available := d.endWindow, d.nendBits
	if available < int(n) {
		for {
			window |= d.readByteFromEnd() << uint(available)
			available += ecSymBits
			if available > ecWindow-ecSymBits {
				break
			}
		}
	}
	ret := window & (1<<n - 1)
	window >>= n
	available -= int(n)
	d.endWindow, d.nendBits = window, available
	d.nbits += int(n)
	return ret
}

// tell returns the bits used so far, rounded up.
func (d *rangeDecoder) tell() int { return d.nbits - bits.Len32(d.rng) }

// tellFrac returns the bits used so far in eighths of a bit.
func (d *rangeDecoder) tellFrac() int {
	correction := [8]uint32{35733, 38967, 42495, 46340, 50535, 55109, 60097, 65535}
	l := bits.Len32(d.rng)
	r := d.rng >> uint(l-16)
	b := r>>12 - 8
	if r > correction[b] {
		b++
	}
	return d.nbits<<bitRes - (l<<3 + int(b))
}

// laplace reads a value of the Laplace distribution that the probability fs
// of zero and the decay describe (the coarse band energies).
func (d *rangeDecoder) laplace(fs uint32, decay int) int {
	const minP, nMin = 1, 16
	val := 0
	fm := d.decodeBin(15)
	var fl uint32
	if fm >= fs {
		val++
		fl = fs
		fs = (32768-minP*(2*nMin)-fs)*uint32(16384-decay)>>15 + minP // the frequency of 1 and of -1
		for fs > minP && fm >= fl+2*fs {
			fs *= 2
			fl += fs
			fs = (fs-2*minP)*uint32(decay)>>15 + minP
			val++
		}
		if fs <= minP {
			di := (fm - fl) >> 1
			val += int(di)
			fl += 2 * di * minP
		}
		if fm < fl+fs {
			val = -val
		} else {
			fl += fs
		}
	}
	d.update(fl, min(fl+fs, 32768), 32768)
	return val
}
