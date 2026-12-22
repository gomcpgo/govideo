package vp8

import "github.com/gomcpgo/govideo/internal/kernels"

// reconstruct makes the samples of macroblock mb at (col, row) of frame f:
// the prediction, from the frame itself or from a reference frame, and what
// res adds to it.
func (d *rowDecoder) reconstruct(f *Frame, mb *mbInfo, res *residue, row, col int) {
	x, y := col*16, row*16
	luma := &f.planes[0]
	if mb.coded && mb.yMode != predB && mb.yMode != mvSplit {
		// The DC coefficients of the luma blocks were coded together.
		var dc [16]int16
		walsh(&res.coeffs[24], &dc)
		for i := range dc {
			res.coeffs[i][0] = dc[i]
		}
	}

	if mb.ref != refIntra {
		d.predictInter(f, mb, x, y)
	} else {
		if mb.yMode == predB {
			// Each part is finished before the next is predicted from it.
			// The parts of the right column have no block above and to
			// their right that is decoded yet, but for the first: they
			// all take the four samples that one takes.
			corner := luma.origin + (y-1)*luma.stride + x + 16
			for i, mode := range mb.modes {
				bx, by := x+i&3*4, y+i>>2*4
				right := luma.origin + (by-1)*luma.stride + bx + 4
				if i&3 == 3 {
					right = corner
				}
				predictPart(luma, bx, by, mode, right)
				if mb.coded {
					res.add(luma, bx, by, i)
				}
			}
		} else {
			predictWhole(luma, x, y, 16, mb.yMode, row, col)
		}
		predictWhole(&f.planes[1], x/2, y/2, 8, mb.uvMode, row, col)
		predictWhole(&f.planes[2], x/2, y/2, 8, mb.uvMode, row, col)
	}
	if !mb.coded {
		return
	}
	if mb.ref != refIntra || mb.yMode != predB {
		for i := 0; i < 16; i++ {
			res.add(luma, x+i&3*4, y+i>>2*4, i)
		}
	}
	for i := 16; i < 24; i++ {
		res.add(&f.planes[1+(i-16)>>2], x/2+i&1*4, y/2+i>>1&1*4, i)
	}
}

// add adds block i of the residue to the 4 by 4 samples at (x, y).
func (res *residue) add(p *plane, x, y, i int) {
	c := &res.coeffs[i]
	o := p.origin + y*p.stride + x
	switch {
	case res.eob[i] > 1:
		idctAdd(p.pix[o:], p.stride, c)
	case c[0] != 0:
		// Only the DC coefficient: the transform of it is one number.
		v := (int(c[0]) + 4) >> 3
		for r := 0; r < 4; r++ {
			row := p.pix[o+r*p.stride:][:4]
			for k := range row {
				row[k] = clamp(int(row[k]) + v)
			}
		}
	}
}

func clamp(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

// walsh is the inverse of the transform of the 16 DC coefficients of the
// luma blocks (RFC 6386 section 14.3). The numbers are held in 16 bits
// between its two passes, as in the reference decoder.
func walsh(in, out *[16]int16) {
	for i := 0; i < 4; i++ {
		a := int(in[i]) + int(in[12+i])
		b := int(in[4+i]) + int(in[8+i])
		c := int(in[4+i]) - int(in[8+i])
		e := int(in[i]) - int(in[12+i])
		out[i] = int16(a + b)
		out[4+i] = int16(c + e)
		out[8+i] = int16(a - b)
		out[12+i] = int16(e - c)
	}
	for i := 0; i < 16; i += 4 {
		a := int(out[i]) + int(out[i+3])
		b := int(out[i+1]) + int(out[i+2])
		c := int(out[i+1]) - int(out[i+2])
		e := int(out[i]) - int(out[i+3])
		out[i] = int16((a + b + 3) >> 3)
		out[i+1] = int16((c + e + 3) >> 3)
		out[i+2] = int16((a - b + 3) >> 3)
		out[i+3] = int16((e - c + 3) >> 3)
	}
}

// idctAdd adds the inverse transform of a block of coefficients to 4 by 4
// samples (RFC 6386 section 14.4): columns first, then rows, with the two
// constants and the rounding of the reference decoder, which every decoder
// must have for its pictures to be the encoder's.
func idctAdd(dst []byte, stride int, c *[16]int16) {
	const (
		cos = 20091 // sqrt(2) cos(pi/8) - 1, in 16 bits
		sin = 35468 // sqrt(2) sin(pi/8), in 16 bits
	)
	var t [16]int16
	for i := 0; i < 4; i++ {
		c0, c1, c2, c3 := int(c[i]), int(c[4+i]), int(c[8+i]), int(c[12+i])
		a := c0 + c2
		b := c0 - c2
		e := c1*sin>>16 - (c3 + c3*cos>>16)
		f := c1 + c1*cos>>16 + c3*sin>>16
		t[i] = int16(a + f)
		t[12+i] = int16(a - f)
		t[4+i] = int16(b + e)
		t[8+i] = int16(b - e)
	}
	for i := 0; i < 4; i++ {
		c0, c1, c2, c3 := int(t[4*i]), int(t[4*i+1]), int(t[4*i+2]), int(t[4*i+3])
		a := c0 + c2
		b := c0 - c2
		e := c1*sin>>16 - (c3 + c3*cos>>16)
		f := c1 + c1*cos>>16 + c3*sin>>16
		row := dst[i*stride:][:4]
		row[0] = clamp(int(row[0]) + (a+f+4)>>3)
		row[3] = clamp(int(row[3]) + (a-f+4)>>3)
		row[1] = clamp(int(row[1]) + (b+e+4)>>3)
		row[2] = clamp(int(row[2]) + (b-e+4)>>3)
	}
}

// predictWhole predicts the n by n samples at (x, y) from the row above
// them and the column to their left (RFC 6386 section 12.2). Where the
// frame ends, those hold what Decoder.edges wrote, but for the DC mode,
// which leaves out a side that is not there.
func predictWhole(p *plane, x, y, n int, mode uint8, row, col int) {
	pix, s := p.pix, p.stride
	o := p.origin + y*s + x
	switch mode {
	case predDC:
		sum, sides := 0, 0
		if row > 0 {
			for _, v := range pix[o-s:][:n] {
				sum += int(v)
			}
			sides++
		}
		if col > 0 {
			for i := 0; i < n; i++ {
				sum += int(pix[o+i*s-1])
			}
			sides++
		}
		dc := byte(128)
		switch sides {
		case 2:
			dc = byte((sum + n) / (2 * n))
		case 1:
			dc = byte((sum + n/2) / n)
		}
		for i := 0; i < n; i++ {
			r := pix[o+i*s:][:n]
			for k := range r {
				r[k] = dc
			}
		}
	case predV:
		for i := 0; i < n; i++ {
			copy(pix[o+i*s:][:n], pix[o-s:][:n])
		}
	case predH:
		for i := 0; i < n; i++ {
			r := pix[o+i*s:][:n]
			v := pix[o+i*s-1]
			for k := range r {
				r[k] = v
			}
		}
	case predTM:
		above := pix[o-s:][:n]
		corner := int(pix[o-s-1])
		for i := 0; i < n; i++ {
			r := pix[o+i*s:][:n]
			v := int(pix[o+i*s-1]) - corner
			for k := range r {
				r[k] = clamp(v + int(above[k]))
			}
		}
	}
}

// predictPart predicts the 4 by 4 samples at (x, y) from the samples around
// them (RFC 6386 section 12.3): four above, four more to the right of
// those, which are at right in the plane, four to the left and the one at
// the corner.
func predictPart(p *plane, x, y int, mode uint8, right int) {
	pix, s := p.pix, p.stride
	o := p.origin + y*s + x
	// e holds the edge in one line: the left column from the bottom up,
	// the corner, then the row above. a, c and l name its three parts.
	var e [13]int
	for i := 0; i < 4; i++ {
		e[3-i] = int(pix[o+i*s-1])
		e[5+i] = int(pix[o-s+i])
		e[9+i] = int(pix[right+i])
	}
	e[4] = int(pix[o-s-1])
	a, c, l := e[5:], e[4], func(i int) int { return e[3-i] }
	// f is the 1 2 1 filter about place i of the edge, and g the mean of
	// places i and i+1.
	f := func(i int) byte { return byte((e[i-1] + 2*e[i] + e[i+1] + 2) >> 2) }
	g := func(i int) byte { return byte((e[i] + e[i+1] + 1) >> 1) }
	var out [16]byte
	switch mode {
	case bDC:
		v := 4
		for i := 0; i < 4; i++ {
			v += a[i] + l(i)
		}
		for i := range out {
			out[i] = byte(v >> 3)
		}
	case bTM:
		for i := range out {
			out[i] = clamp(l(i>>2) + a[i&3] - c)
		}
	case bVE:
		for i := range out {
			out[i] = f(5 + i&3)
		}
	case bHE:
		for i := range out {
			r := i >> 2
			if r == 3 {
				out[i] = byte((l(2) + 3*l(3) + 2) >> 2)
			} else {
				out[i] = f(3 - r)
			}
		}
	case bLD:
		for i := range out {
			if k := i>>2 + i&3; k == 6 {
				out[i] = byte((a[6] + 3*a[7] + 2) >> 2)
			} else {
				out[i] = f(6 + k)
			}
		}
	case bRD:
		for i := range out {
			out[i] = f(4 - i>>2 + i&3)
		}
	case bVR:
		out = [16]byte{
			g(4), g(5), g(6), g(7),
			f(4), f(5), f(6), f(7),
			f(3), g(4), g(5), g(6),
			f(2), f(4), f(5), f(6),
		}
	case bVL:
		out = [16]byte{
			g(5), g(6), g(7), g(8),
			f(6), f(7), f(8), f(9),
			g(6), g(7), g(8), f(10),
			f(7), f(8), f(9), f(11),
		}
	case bHD:
		out = [16]byte{
			g(3), f(4), f(5), f(6),
			g(2), f(3), g(3), f(4),
			g(1), f(2), g(2), f(3),
			g(0), f(1), g(1), f(2),
		}
	case bHU:
		last := byte(l(3))
		out = [16]byte{
			g(2), f(2), g(1), f(1),
			g(1), f(1), g(0), byte((l(2) + 3*l(3) + 2) >> 2),
			g(0), byte((l(2) + 3*l(3) + 2) >> 2), last, last,
			last, last, last, last,
		}
	}
	for i := 0; i < 4; i++ {
		copy(pix[o+i*s:][:4], out[4*i:])
	}
}

// predictInter predicts the macroblock at (x, y) from its reference frame
// (RFC 6386 section 18): the luma block whole or in sixteen parts, and each
// chroma block whole or in four, with vectors made from the luma ones.
func (d *rowDecoder) predictInter(f *Frame, mb *mbInfo, x, y int) {
	ref := d.ref[mb.ref]
	if mb.yMode != mvSplit {
		d.motion(&f.planes[0], &ref.planes[0], x, y, 16, mb.mv)
		// Half the luma vector, rounded away from zero, is the chroma
		// vector in eighths of a chroma sample.
		v := motion{half(mb.mv.x), half(mb.mv.y)}
		if d.fullPixel {
			v.x, v.y = v.x&^7, v.y&^7
		}
		d.motion(&f.planes[1], &ref.planes[1], x/2, y/2, 8, v)
		d.motion(&f.planes[2], &ref.planes[2], x/2, y/2, 8, v)
		return
	}
	for i, v := range mb.mvs {
		d.motion(&f.planes[0], &ref.planes[0], x+i&3*4, y+i>>2*4, 4, v)
	}
	for i := 0; i < 4; i++ {
		// The mean of the vectors of the four luma parts over this part.
		k := i&1*2 + i>>1*8
		sx := int(mb.mvs[k].x) + int(mb.mvs[k+1].x) + int(mb.mvs[k+4].x) + int(mb.mvs[k+5].x)
		sy := int(mb.mvs[k].y) + int(mb.mvs[k+1].y) + int(mb.mvs[k+4].y) + int(mb.mvs[k+5].y)
		v := motion{eighth(sx), eighth(sy)}
		if d.fullPixel {
			v.x, v.y = v.x&^7, v.y&^7
		}
		cx, cy := x/2+i&1*4, y/2+i>>1*4
		d.motion(&f.planes[1], &ref.planes[1], cx, cy, 4, v)
		d.motion(&f.planes[2], &ref.planes[2], cx, cy, 4, v)
	}
}

func half(v int16) int16 {
	if v < 0 {
		return int16((int(v) - 1) / 2)
	}
	return int16((int(v) + 1) / 2)
}

func eighth(sum int) int16 {
	if sum < 0 {
		return int16((sum - 4) / 8)
	}
	return int16((sum + 4) / 8)
}

// motion writes the n by n samples of dst at (x, y) from ref moved by v,
// which is in eighths of a sample. Between samples the picture is the
// filter of the stream's version, along the rows first and then down the
// columns, each pass rounded to 8 bits (RFC 6386 section 18.3).
//
// Outside the reference picture a vector finds the nearest sample of it.
// The plane holds that for an edge of some width (plane.extend); a block
// that lies wholly outside is moved to just outside, where it reads the
// same samples.
func (d *rowDecoder) motion(dst, ref *plane, x, y, n int, v motion) {
	px, py := x+int(v.x>>3), y+int(v.y>>3)
	fx, fy := int(v.x&7), int(v.y&7)
	px = min(max(px, -(n+3)), ref.w+2)
	py = min(max(py, -(n+3)), ref.h+2)
	s := ref.stride
	src := ref.pix[ref.origin+py*s+px:]
	out := dst.pix[dst.origin+y*dst.stride+x:]
	switch {
	case fx == 0 && fy == 0:
		for i := 0; i < n; i++ {
			copy(out[i*dst.stride:][:n], src[i*s:])
		}
	case fy == 0:
		taps(out, dst.stride, ref.pix[ref.origin+py*s+px-2:], s, 1, n, n, &d.filters[fx])
	case fx == 0:
		taps(out, dst.stride, ref.pix[ref.origin+(py-2)*s+px:], s, s, n, n, &d.filters[fy])
	default:
		// The rows the second pass reads: two above the block and three
		// below it, and two more that it gives no weight.
		taps(d.tmp[:], 16, ref.pix[ref.origin+(py-2)*s+px-2:], s, 1, n, n+5, &d.filters[fx])
		taps(out, dst.stride, d.tmp[:], 16, 16, n, n, &d.filters[fy])
	}
}

// taps writes w by h samples to dst, each the sum of six samples of src,
// step apart from its own place on (1 or ss), weighted by the first six of
// f, over 128, rounded and clipped to a byte. Where it has vector code that
// is kernels.EightTap, whose last two weights are none; the scalar code
// reads six samples and not eight, which is faster. Either may read as far
// as EightTap does.
func taps(dst []byte, ds int, src []byte, ss, step, w, h int, f *[8]int16) {
	switch {
	case kernels.Vector():
		kernels.EightTap(dst, ds, src, ss, step, w, h, f)
	case step == 1:
		filterRows(dst, ds, src, ss, w, h, (*[6]int16)(f[:6]))
	default:
		filterColumns(dst, ds, src, ss, w, h, (*[6]int16)(f[:6]))
	}
}

// filterRows writes w by h samples, each the six samples of src from its
// place on, in the row, weighted by f.
func filterRows(dst []byte, ds int, src []byte, ss, w, h int, f *[6]int16) {
	f0, f1, f2, f3, f4, f5 := int(f[0]), int(f[1]), int(f[2]), int(f[3]), int(f[4]), int(f[5])
	for y := 0; y < h; y++ {
		in := src[y*ss:][:w+5]
		out := dst[y*ds:][:w]
		for x := range out {
			out[x] = clamp((int(in[x])*f0 + int(in[x+1])*f1 + int(in[x+2])*f2 + int(in[x+3])*f3 + int(in[x+4])*f4 + int(in[x+5])*f5 + 64) >> 7)
		}
	}
}

// filterColumns is filterRows down the columns: each sample is made of the
// six of src from its place on, one row apart.
func filterColumns(dst []byte, ds int, src []byte, ss, w, h int, f *[6]int16) {
	f0, f1, f2, f3, f4, f5 := int(f[0]), int(f[1]), int(f[2]), int(f[3]), int(f[4]), int(f[5])
	for y := 0; y < h; y++ {
		in := src[y*ss:][:5*ss+w]
		out := dst[y*ds:][:w]
		for x := range out {
			out[x] = clamp((int(in[x])*f0 + int(in[x+ss])*f1 + int(in[x+2*ss])*f2 + int(in[x+3*ss])*f3 + int(in[x+4*ss])*f4 + int(in[x+5*ss])*f5 + 64) >> 7)
		}
	}
}
