package vp9

// The inverse transforms (section 8.7). They are written as the
// specification states them, a rotation at a time on an array t, since a
// decoder must round exactly where it does: only what is zero is skipped.

func round2(v int64, n uint) int32 { return int32((v + 1<<(n-1)) >> n) }

// cos64 returns 16384 cos(angle pi/64), rounded; sin64 the sine.
func cos64(angle int) int64 {
	a := angle & 127
	switch {
	case a <= 32:
		return int64(cos64Lookup[a])
	case a <= 64:
		return -int64(cos64Lookup[64-a])
	case a <= 96:
		return -int64(cos64Lookup[a-64])
	}
	return int64(cos64Lookup[128-a])
}

func sin64(angle int) int64 { return cos64(angle - 32) }

// brev5 is a number of five bits with its bits in the opposite order; of
// fewer bits, it is that shifted down.
var brev5 = [32]uint8{0, 16, 8, 24, 4, 20, 12, 28, 2, 18, 10, 26, 6, 22, 14, 30, 1, 17, 9, 25, 5, 21, 13, 29, 3, 19, 11, 27, 7, 23, 15, 31}

// rotate is the function B of the specification: t[a] and t[b] turned by
// an angle, and exchanged when flip is set.
func rotate(t []int32, a, b, angle int, flip bool) {
	c, s := cos64(angle), sin64(angle)
	x := int64(t[a])*c - int64(t[b])*s
	y := int64(t[a])*s + int64(t[b])*c
	t[a], t[b] = round2(x, 14), round2(y, 14)
	if flip {
		t[a], t[b] = t[b], t[a]
	}
}

// hadamard is the function H: the sum and the difference of two entries.
func hadamard(t []int32, a, b int, flip bool) {
	if flip {
		a, b = b, a
	}
	t[a], t[b] = t[a]+t[b], t[a]-t[b]
}

// idct transforms the first 1<<n entries of t, which are in the order the
// permutation of section 8.7.1.2 leaves them in (section 8.7.1.3).
func idct(t []int32, n int) {
	n0, n1, n2, n3 := 1<<n, 1<<n>>1, 1<<n>>2, 1<<n>>3
	if n == 2 {
		rotate(t, 0, 1, 16, true)
	} else {
		idct(t, n-1)
	}
	for i := 0; i < n2; i++ {
		rotate(t, n1+i, n0-1-i, 32-int(brev5[n1+i]), false)
	}
	if n >= 3 {
		for i := 0; i < n3; i++ {
			for j := 0; j < 2; j++ {
				hadamard(t, n1+4*i+2*j, n1+1+4*i+2*j, j == 1)
			}
		}
	}
	if n == 5 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				rotate(t, n0-n+3-n2*j-4*i, n1+n-4+n2*j+4*i, 28-16*i+56*j, true)
			}
		}
		for i := 0; i < 2; i++ {
			for j := 0; j < 4; j++ {
				hadamard(t, n1+n3*j+i, n1+n2-5+n3*j-i, j&1 == 1)
			}
		}
	}
	if n >= 4 {
		for i := 0; i <= n-4; i++ {
			for j := 0; j < 2; j++ {
				rotate(t, n0-n+2-i-n2*j, n1+n-3+i+n2*j, 24+48*j, true)
			}
		}
		for i := 0; i < 2*n-6; i++ {
			for j := 0; j < 2; j++ {
				hadamard(t, n1+n2*j+i, n1+n2-1+n2*j-i, j&1 == 1)
			}
		}
	}
	if n >= 3 {
		for i := 0; i < n3; i++ {
			rotate(t, n0-n3-1-i, n1+n3+i, 16, true)
		}
	}
	for i := 0; i < n1; i++ {
		hadamard(t, i, n0-1-i, false)
	}
}

// iadst4 is the inverse sine transform of four entries (section 8.7.1.6).
func iadst4(t []int32) {
	const s1, s2, s3, s4 = 5283, 9929, 13377, 15212
	t0, t1, t2, t3 := int64(t[0]), int64(t[1]), int64(t[2]), int64(t[3])
	x0 := s1*t0 + s4*t2 + s2*t3
	x1 := s2*t0 - s1*t2 - s4*t3
	x2 := s3 * (t0 - t2 + t3)
	x3 := s3 * t1
	t[0] = round2(x0+x3, 14)
	t[1] = round2(x1+x3, 14)
	t[2] = round2(x2, 14)
	t[3] = round2(x0+x1-x3, 14)
}

// iadst is the inverse sine transform of 8 or 16 entries (sections 8.7.1.7
// and 8.7.1.8), with the sums of its first stages held in more bits, in s.
func iadst(t []int32, n int) {
	n0 := 1 << n
	var s [16]int64
	var copyT [16]int32
	rot := func(a, b, angle int) { // the function SB, with the exchange
		c, sn := cos64(angle), sin64(angle)
		s[b] = int64(t[a])*c - int64(t[b])*sn
		s[a] = int64(t[a])*sn + int64(t[b])*c
	}
	sum := func(a, b int) { // the function SH
		t[a], t[b] = round2(s[a]+s[b], 14), round2(s[a]-s[b], 14)
	}
	copy(copyT[:], t[:n0])
	for i := 0; i < n0/2; i++ {
		t[2*i] = copyT[n0-1-2*i]
		t[2*i+1] = copyT[2*i]
	}
	if n == 3 {
		for i := 0; i < 4; i++ {
			rot(2*i, 1+2*i, 30-8*i)
		}
		for i := 0; i < 4; i++ {
			sum(i, 4+i)
		}
		for i := 0; i < 2; i++ {
			rot(4+3*i, 5+i, 24-16*i)
		}
		for i := 0; i < 2; i++ {
			sum(4+i, 6+i)
		}
		for i := 0; i < 2; i++ {
			hadamard(t, i, 2+i, false)
		}
		for i := 0; i < 2; i++ {
			rotate(t, 2+4*i, 3+4*i, 16, true)
		}
		copy(copyT[:], t[:8])
		for i := 0; i < 8; i++ {
			a, b, c := i>>2&1, i>>1&1, i&1
			t[i] = copyT[4*(c^b)+2*(b^a)+a]
		}
		for i := 1; i < 8; i += 2 {
			t[i] = -t[i]
		}
		return
	}
	for i := 0; i < 8; i++ {
		rot(2*i, 1+2*i, 31-4*i)
	}
	for i := 0; i < 8; i++ {
		sum(i, 8+i)
	}
	for i := 0; i < 4; i++ {
		rot(8+2*i, 9+2*i, 28-16*i)
	}
	for i := 0; i < 4; i++ {
		sum(8+i, 12+i)
	}
	for i := 0; i < 4; i++ {
		hadamard(t, i, 4+i, false)
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			rot(4+8*i+3*j, 5+8*i+j, 24-16*j)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			sum(4+8*j+i, 6+8*j+i)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			hadamard(t, 8*j+i, 2+8*j+i, false)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			rotate(t, 2+4*j+8*i, 3+4*j+8*i, 48+64*(i^j), false)
		}
	}
	copy(copyT[:], t[:16])
	for i := 0; i < 16; i++ {
		a, b, c, e := i>>3&1, i>>2&1, i>>1&1, i&1
		t[i] = copyT[8*(e^c)+4*(c^b)+2*(b^a)+a]
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			t[1+12*j+2*i] = -t[1+12*j+2*i]
		}
	}
}

// iwht is the inverse of the transform of lossless frames (section
// 8.7.1.10).
func iwht(t []int32, shift uint) {
	a, c, d, b := t[0]>>shift, t[1]>>shift, t[2]>>shift, t[3]>>shift
	a += c
	d -= b
	e := (a - d) >> 1
	b = e - b
	c = e - c
	a -= b
	d += c
	t[0], t[1], t[2], t[3] = a, b, c, d
}

// transform1 transforms the 1<<n entries of t: with the sine transform
// when sine is set, else the cosine transform.
func transform1(t []int32, n int, sine bool) {
	switch {
	case !sine:
		var copyT [32]int32
		n0 := 1 << n
		copy(copyT[:], t[:n0])
		for i := 0; i < n0; i++ {
			t[i] = copyT[brev5[i]>>(5-n)]
		}
		idct(t, n)
	case n == 2:
		iadst4(t)
	default:
		iadst(t, n)
	}
}

// reconstruct adds to the samples of a transform block at (x, y) what its
// coefficients, of which the first eob of the scan were read, come to
// (section 8.6.2).
func (d *tileDecoder) reconstruct(plane, x, y int, txSize uint8, eob int) {
	b := &d.block
	n := 2 + int(txSize)
	n0 := 1 << n
	coef := b.tokens[:n0*n0]
	p := &d.cur.planes[plane]
	pix := p.pix[p.origin+y*p.stride+x:]

	// The quantizers (section 8.6.1): those of the frame, or of the
	// block's segment.
	q := d.baseQ
	if d.segFeature(segQ) {
		q = d.seg.data[b.segment][segQ]
		if !d.seg.abs {
			q += d.baseQ
		}
		q = min(max(q, 0), 255)
	}
	at := func(t *[256]int16, i int) int32 { return int32(t[min(max(i, 0), 255)]) }
	dc, ac := at(&dcQLookup, q+d.yDC), at(&acQLookup, q)
	if plane > 0 {
		dc, ac = at(&dcQLookup, q+d.uvDC), at(&acQLookup, q+d.uvAC)
	}
	denom := int32(1)
	if txSize == 3 {
		denom = 2
	}

	first := coef[0] * dc / denom
	if d.lossless {
		for i := range coef {
			coef[i] *= ac
		}
		coef[0] = first
		for i := 0; i < 4; i++ {
			iwht(coef[4*i:][:4], 2)
		}
		var t [4]int32
		for j := 0; j < 4; j++ {
			t = [4]int32{coef[j], coef[4+j], coef[8+j], coef[12+j]}
			iwht(t[:], 0)
			for i := 0; i < 4; i++ {
				o := i*p.stride + j
				pix[o] = clip(int32(pix[o]) + t[i])
			}
		}
		return
	}

	if eob == 1 && b.txType == dctDCT {
		// Only the first coefficient: each pass of the transform makes
		// of it one number for the whole row or column.
		v := round2(int64(first)*11585, 14)
		v = round2(int64(v)*11585, 14)
		v = round2(int64(v), uint(min(6, n+2)))
		for i := 0; i < n0; i++ {
			row := pix[i*p.stride:][:n0]
			for j := range row {
				row[j] = clip(int32(row[j]) + v)
			}
		}
		return
	}

	// The rows that hold coefficients, then every column.
	rows := 1
	for i := range coef {
		if coef[i] != 0 {
			coef[i] = coef[i] * ac / denom
			rows = i/n0 + 1
		}
	}
	coef[0] = first
	rowSine := b.txType == dctADST || b.txType == adstADST
	colSine := b.txType == adstDCT || b.txType == adstADST
	for i := 0; i < rows; i++ {
		transform1(coef[i*n0:][:n0], n, rowSine)
	}
	var t [32]int32
	shift := uint(min(6, n+2))
	for j := 0; j < n0; j++ {
		for i := 0; i < n0; i++ {
			t[i] = coef[i*n0+j]
		}
		transform1(t[:n0], n, colSine)
		for i := 0; i < n0; i++ {
			o := i*p.stride + j
			pix[o] = clip(int32(pix[o]) + round2(int64(t[i]), shift))
		}
	}
}

func clip(v int32) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}
