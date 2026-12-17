package vp8

// zigzag is the place in a block of the n-th coefficient read, and
// coeffBand the set of probabilities the n-th coefficient is read with
// (RFC 6386 section 13).
var (
	zigzag    = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}
	coeffBand = [16]uint8{0, 1, 2, 3, 6, 4, 5, 6, 6, 6, 6, 6, 6, 6, 6, 7}
)

// The probabilities of the extra bits of the large coefficients, the
// highest bit first, and the smallest value of each kind.
var (
	extraBits = [4][]uint8{
		{173, 148, 140},
		{176, 155, 140, 135},
		{180, 157, 141, 134, 130},
		{254, 254, 243, 230, 196, 177, 153, 140, 133, 130, 129},
	}
	extraBase = [4]int{11, 19, 35, 67}
)

// residue is what a macroblock adds to its prediction. Blocks 0 to 15 are
// luma, 16 to 19 and 20 to 23 the two chroma planes, and 24 the block that
// holds the DC coefficients of the luma blocks, which a macroblock
// predicted in parts does not have.
type residue struct {
	coeffs [25][16]int16 // multiplied by their quantizers
	eob    [25]uint8     // how many places of each block were read
}

// tokens reads the coefficients of macroblock mb into res, which is left as
// it was when mb has none. above holds, for this column, whether the blocks
// above had coefficients; left the same for the blocks to the left.
func (d *Decoder) tokens(b *boolDecoder, mb *mbInfo, above, left *[9]uint8, res *residue) {
	whole := mb.yMode != predB && mb.yMode != mvSplit
	mb.coded = false
	if mb.skip {
		for i := 0; i < 8; i++ {
			left[i], above[i] = 0, 0
		}
		if whole {
			left[8], above[8] = 0, 0
		}
		return
	}
	res.coeffs = [25][16]int16{}
	q := &d.dequant[0]
	if d.seg.enabled {
		q = &d.dequant[mb.segment]
	}
	first, probs := 0, &d.probs.coeff[3]
	if whole {
		n := block(b, &d.probs.coeff[1], int(above[8]+left[8]), 0, &q[2], &res.coeffs[24])
		res.eob[24] = uint8(n)
		above[8], left[8] = 0, 0
		if n > 0 {
			above[8], left[8], mb.coded = 1, 1, true
		}
		first, probs = 1, &d.probs.coeff[0]
	}
	for i := 0; i < 16; i++ {
		a, l := &above[i&3], &left[i>>2]
		n := block(b, probs, int(*a+*l), first, &q[0], &res.coeffs[i])
		res.eob[i] = uint8(n)
		*a, *l = 0, 0
		if n > first {
			*a, *l, mb.coded = 1, 1, true
		}
	}
	for i := 16; i < 24; i++ {
		c := 4 + (i-16)>>2*2
		a, l := &above[c+i&1], &left[c+i>>1&1]
		n := block(b, &d.probs.coeff[2], int(*a+*l), 0, &q[1], &res.coeffs[i])
		res.eob[i] = uint8(n)
		*a, *l = 0, 0
		if n > 0 {
			*a, *l, mb.coded = 1, 1, true
		}
	}
}

// block reads the coefficients of one block from the n-th on, and returns
// how many places of the block were read, first included. ctx is how many
// of the blocks above and to the left had coefficients. After each
// coefficient the probabilities to read the next with depend on its size:
// zero, one, or more.
func block(b *boolDecoder, probs *[8][3][11]uint8, ctx, n int, q *[2]int32, out *[16]int16) int {
	p := &probs[coeffBand[n]][ctx]
	if b.bool(p[0]) == 0 {
		return n // no more coefficients
	}
	for {
		for b.bool(p[1]) == 0 {
			// A zero. No end of block follows one.
			n++
			if n == 16 {
				return 16
			}
			p = &probs[coeffBand[n]][0]
		}
		v, next := 1, 1
		if b.bool(p[2]) == 1 {
			next = 2
			switch {
			case b.bool(p[3]) == 0:
				v = 2
				if b.bool(p[4]) == 1 {
					v = 3 + b.bool(p[5])
				}
			case b.bool(p[6]) == 0:
				if b.bool(p[7]) == 0 {
					v = 5 + b.bool(159)
				} else {
					v = 7 + b.bool(165)<<1
					v += b.bool(145)
				}
			default:
				kind := b.bool(p[8]) << 1
				kind += b.bool(p[9+kind>>1])
				v = 0
				for _, e := range extraBits[kind] {
					v = v<<1 | b.bool(e)
				}
				v += extraBase[kind]
			}
		}
		if b.flag() {
			v = -v
		}
		f := q[1]
		if n == 0 {
			f = q[0]
		}
		out[zigzag[n]] = int16(int32(v) * f)
		n++
		if n == 16 {
			return 16
		}
		p = &probs[coeffBand[n]][next]
		if b.bool(p[0]) == 0 {
			return n
		}
	}
}
