//go:build goexperiment.simd && !purego && (arm64 || amd64)

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// The vector form of smoothLine takes sixteen lines at a time, a byte each.
// All three filters are worked out for the lines that some line needs them
// on, and each line takes the one its samples ask for. What decides is kept
// as a byte that is zero where a line passes the test, so that the tests of
// the narrow, the eight and the sixteen sample filter build on one another.
//
// The narrow filter is made in signed bytes, whose saturating sums and
// differences are the clipping the format asks for: adding three times the
// step across the edge one step after another, each sum clipped, is the same
// as clipping the whole, since the three go the same way. The wide filters
// are moving sums in 16 bits, made for two halves of the lines.
//
// The two architectures have the same operations here but for a few, which
// edge_arm64.go and edge_amd64.go give under one name: widenA and widenB
// take each half of the lines to 16 bits and joinAB puts them back
// together; div8 and div16 shift 16 bits down; sdiv8 shifts signed bytes
// down by three; anyZero and allZero look at all bytes of a vector; turn8
// makes rows of columns.

// edgeTail[n] leaves the first n of sixteen lines alone and fails the rest.
var edgeTail = func() (t [17][16]uint8) {
	for n := range t {
		for i := n; i < 16; i++ {
			t[n][i] = 255
		}
	}
	return t
}()

// apart is how far a and b differ.
func apart(a, b archsimd.Uint8x16) archsimd.Uint8x16 {
	return a.SubSaturated(b).Or(b.SubSaturated(a))
}

func edgeLoad(pix []byte, o int) archsimd.Uint8x16 {
	return archsimd.LoadUint8x16Array((*[16]byte)(pix[o:]))
}

func edgeStore(pix []byte, o int, v archsimd.Uint8x16) { v.StoreArray((*[16]byte)(pix[o:])) }

func smoothRows(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	if !Vector() {
		smoothRowsScalar(pix, o, stride, n, width, lim)
		return
	}
	for ; n > 0; n -= 16 {
		smoothRowsVector(pix, o, stride, min(n, 16), width, lim)
		o += 16
	}
}

// smoothColumns takes sixteen rows at a time, which are
// turned into sixteen columns of working memory, filtered as rows and turned
// back. A last group of eight rows is taken twice over, as both halves of
// the sixteen; fewer are left to the scalar code.
func smoothColumns(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	if !Vector() {
		smoothColumnsScalar(pix, o, stride, n, width, lim)
		return
	}
	var t [16 * 16]byte
	for n >= 8 {
		second, rows := 8*stride, 16
		if n < 16 {
			second, rows = 0, 8
		}
		if width < 2 {
			turnIn(&t, 4, pix[o-4:], stride, second)
		} else {
			turnIn(&t, 0, pix[o-8:], stride, second)
			turnIn(&t, 8, pix[o:], stride, second)
		}
		if smoothRowsVector(t[:], 8*16, 16, 16, width, lim) {
			if width < 2 {
				turnOut(pix[o-4:], stride, second, &t, 4)
			} else {
				turnOut(pix[o-8:], stride, second, &t, 0)
				turnOut(pix[o:], stride, second, &t, 8)
			}
		}
		o += rows * stride
		n -= rows
	}
	if n > 0 {
		smoothColumnsScalar(pix, o, stride, n, width, lim)
	}
}

// smoothRowsVector filters n lines, up to sixteen, of the edge between two
// rows. It reports whether it changed anything.
func smoothRowsVector(pix []byte, o, s, n, width int, lim *EdgeLimits) bool {
	p3, p2, p1, p0 := edgeLoad(pix, o-4*s), edgeLoad(pix, o-3*s), edgeLoad(pix, o-2*s), edgeLoad(pix, o-s)
	q0, q1, q2, q3 := edgeLoad(pix, o), edgeLoad(pix, o+s), edgeLoad(pix, o+2*s), edgeLoad(pix, o+3*s)
	var zero archsimd.Uint8x16
	one := archsimd.BroadcastUint8x16(1)

	// Whether the line is filtered at all.
	step := apart(p1, p0).Max(apart(q1, q0))
	most := step.Max(apart(p3, p2)).Max(apart(p2, p1)).Max(apart(q2, q1)).Max(apart(q3, q2))
	jump := apart(p0, q0)
	jump = jump.AddSaturated(jump).AddSaturated(apart(p1, q1).SubSaturated(one).Average(zero)) // the last one halved, rounded down
	off := most.SubSaturated(archsimd.BroadcastUint8x16(lim.Limit)).
		Or(jump.SubSaturated(archsimd.BroadcastUint8x16(lim.Across))).
		Or(archsimd.LoadUint8x16Array(&edgeTail[n]))
	if !anyZero(off) {
		return false
	}

	// Whether it is flat near the edge, and whether as far as the widest
	// filter reads.
	flat, flats, wides := off, false, false
	if width > 0 {
		flat = step.Max(apart(p2, p0)).Max(apart(q2, q0)).Max(apart(p3, p0)).Max(apart(q3, q0)).SubSaturated(one).Or(off)
		flats = anyZero(flat)
	}
	var wide archsimd.Uint8x16
	var w edgeWide
	if flats && width == 2 {
		p7, p6, p5, p4 := edgeLoad(pix, o-8*s), edgeLoad(pix, o-7*s), edgeLoad(pix, o-6*s), edgeLoad(pix, o-5*s)
		q4, q5, q6, q7 := edgeLoad(pix, o+4*s), edgeLoad(pix, o+5*s), edgeLoad(pix, o+6*s), edgeLoad(pix, o+7*s)
		wide = apart(p4, p0).Max(apart(p5, p0)).Max(apart(p6, p0)).Max(apart(p7, p0)).
			Max(apart(q4, q0)).Max(apart(q5, q0)).Max(apart(q6, q0)).Max(apart(q7, q0)).SubSaturated(one).Or(flat)
		if wides = anyZero(wide); wides {
			w = edgeWide{p7, p6, p5, p4, p3, p2, p1, p0, q0, q1, q2, q3, q4, q5, q6, q7}
			if allZero(wide) {
				w.smooth(pix, o, s, wide)
				return true
			}
		}
	}

	r2, r1, r0, t0, t1, t2 := p2, p1, p0, q0, q1, q2 // what becomes of them
	if !flats || !allZero(flat) {
		sign := archsimd.BroadcastUint8x16(0x80)
		sp1, sp0 := p1.Xor(sign).BitsToInt8(), p0.Xor(sign).BitsToInt8()
		sq0, sq1 := q0.Xor(sign).BitsToInt8(), q1.Xor(sign).BitsToInt8()
		even := step.SubSaturated(archsimd.BroadcastUint8x16(lim.Thresh)).Equal(zero) // no detail next to the edge
		f := archsimd.Int8x16{}.IfElse(even, sp1.SubSaturated(sq1))
		d := sq0.SubSaturated(sp0)
		f = f.AddSaturated(d).AddSaturated(d).AddSaturated(d).Masked(off.Equal(zero))
		f1 := sdiv8(f.AddSaturated(archsimd.BroadcastInt8x16(4)))
		f2 := sdiv8(f.AddSaturated(archsimd.BroadcastInt8x16(3)))
		r0 = sp0.AddSaturated(f2).ToBits().Xor(sign)
		t0 = sq0.SubSaturated(f1).ToBits().Xor(sign)
		f3 := f1.ToBits().Xor(sign).Average(sign).Xor(sign).BitsToInt8().Masked(even) // (f1+1)/2, rounded down
		r1 = sp1.AddSaturated(f3).ToBits().Xor(sign)
		t1 = sq1.SubSaturated(f3).ToBits().Xor(sign)
	}
	if flats {
		in := flat.Equal(zero)
		p3a, p2a, p1a, p0a := widenA(p3), widenA(p2), widenA(p1), widenA(p0)
		q0a, q1a, q2a, q3a := widenA(q0), widenA(q1), widenA(q2), widenA(q3)
		p3b, p2b, p1b, p0b := widenB(p3), widenB(p2), widenB(p1), widenB(p0)
		q0b, q1b, q2b, q3b := widenB(q0), widenB(q1), widenB(q2), widenB(q3)
		half := archsimd.BroadcastUint16x8(4)
		a := p3a.Add(p3a).Add(p3a).Add(p2a).Add(p1a).Add(p0a).Add(q0a).Add(half)
		b := p3b.Add(p3b).Add(p3b).Add(p2b).Add(p1b).Add(p0b).Add(q0b).Add(half)
		r2 = joinAB(div8(a.Add(p2a)), div8(b.Add(p2b))).IfElse(in, r2)
		a, b = a.Add(q1a).Sub(p3a), b.Add(q1b).Sub(p3b)
		r1 = joinAB(div8(a.Add(p1a)), div8(b.Add(p1b))).IfElse(in, r1)
		a, b = a.Add(q2a).Sub(p3a), b.Add(q2b).Sub(p3b)
		r0 = joinAB(div8(a.Add(p0a)), div8(b.Add(p0b))).IfElse(in, r0)
		a, b = a.Add(q3a).Sub(p3a), b.Add(q3b).Sub(p3b)
		t0 = joinAB(div8(a.Add(q0a)), div8(b.Add(q0b))).IfElse(in, t0)
		a, b = a.Add(q3a).Sub(p2a), b.Add(q3b).Sub(p2b)
		t1 = joinAB(div8(a.Add(q1a)), div8(b.Add(q1b))).IfElse(in, t1)
		a, b = a.Add(q3a).Sub(p1a), b.Add(q3b).Sub(p1b)
		t2 = joinAB(div8(a.Add(q2a)), div8(b.Add(q2b))).IfElse(in, t2)
		edgeStore(pix, o-3*s, r2)
		edgeStore(pix, o+2*s, t2)
	}
	edgeStore(pix, o-2*s, r1)
	edgeStore(pix, o-s, r0)
	edgeStore(pix, o, t0)
	edgeStore(pix, o+s, t1)
	if wides {
		w.smooth(pix, o, s, wide)
	}
	return true
}

// edgeWide is the sixteen samples of each line across the edge, from p7 to
// q7, before any filter.
type edgeWide [16]archsimd.Uint8x16

// smooth writes the fourteen samples the widest filter changes on the lines
// where wide is zero.
func (w *edgeWide) smooth(pix []byte, o, s int, wide archsimd.Uint8x16) {
	in := wide.Equal(archsimd.Uint8x16{})
	var va, vb [16]archsimd.Uint16x8
	for i := range w {
		va[i], vb[i] = widenA(w[i]), widenB(w[i])
	}
	half := archsimd.BroadcastUint16x8(8)
	a, b := va[0].ShiftAllLeft(3).Add(half), vb[0].ShiftAllLeft(3).Add(half)
	for i := 1; i < 8; i++ {
		a, b = a.Add(va[i]), b.Add(vb[i])
	}
	at := o - 7*s
	for i := 1; i < 15; i++ {
		to, from := min(i+7, 15), max(i-8, 0)
		a, b = a.Add(va[to]).Sub(va[from]), b.Add(vb[to]).Sub(vb[from])
		v := joinAB(div16(a.Add(va[i])), div16(b.Add(vb[i])))
		edgeStore(pix, at, v.IfElse(in, edgeLoad(pix, at)))
		at += s
	}
}

// halves loads the eight bytes at i and the eight at j into one vector.
func halves(p []byte, i, j int) archsimd.Uint8x16 {
	return edgeLoad(p, i).ReshapeToUint64s().InterleaveLo(edgeLoad(p, j).ReshapeToUint64s()).ReshapeToUint8s()
}

// putHalves is halves the other way.
func putHalves(p []byte, i, j int, v archsimd.Uint8x16) {
	u := v.ReshapeToUint64s()
	binary.LittleEndian.PutUint64(p[i:], u.GetElem(0))
	binary.LittleEndian.PutUint64(p[j:], u.GetElem(1))
}

// turnIn writes eight columns of src as the rows of t from row at on: eight
// rows of src, and eight more from second on.
func turnIn(t *[16 * 16]byte, at int, src []byte, s, second int) {
	r0, r1, r2, r3, r4, r5, r6, r7 := turn8(
		halves(src, 0, second), halves(src, s, second+s), halves(src, 2*s, second+2*s), halves(src, 3*s, second+3*s),
		halves(src, 4*s, second+4*s), halves(src, 5*s, second+5*s), halves(src, 6*s, second+6*s), halves(src, 7*s, second+7*s))
	to := t[at*16:][:8*16]
	edgeStore(to, 0, r0)
	edgeStore(to, 1*16, r1)
	edgeStore(to, 2*16, r2)
	edgeStore(to, 3*16, r3)
	edgeStore(to, 4*16, r4)
	edgeStore(to, 5*16, r5)
	edgeStore(to, 6*16, r6)
	edgeStore(to, 7*16, r7)
}

// turnOut is turnIn the other way.
func turnOut(dst []byte, s, second int, t *[16 * 16]byte, at int) {
	from := t[at*16:][:8*16]
	r0, r1, r2, r3, r4, r5, r6, r7 := turn8(
		edgeLoad(from, 0), edgeLoad(from, 1*16), edgeLoad(from, 2*16), edgeLoad(from, 3*16),
		edgeLoad(from, 4*16), edgeLoad(from, 5*16), edgeLoad(from, 6*16), edgeLoad(from, 7*16))
	putHalves(dst, 0, second, r0)
	putHalves(dst, s, second+s, r1)
	putHalves(dst, 2*s, second+2*s, r2)
	putHalves(dst, 3*s, second+3*s, r3)
	putHalves(dst, 4*s, second+4*s, r4)
	putHalves(dst, 5*s, second+5*s, r5)
	putHalves(dst, 6*s, second+6*s, r6)
	putHalves(dst, 7*s, second+7*s, r7)
}
