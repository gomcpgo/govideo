//go:build goexperiment.simd && !purego && (arm64 || amd64)

package kernels

import "simd/archsimd"

// The vector form of vp8Line takes sixteen lines at a time, a byte each:
// eight of one slice in the low half of a vector and eight of the other in
// the high half. The edges between rows are loaded as they lie; those
// between columns are turned into rows first, as smoothColumns does. The
// arithmetic is that of edge_simd.go: signed bytes whose saturating sums are
// the clipping of the format. The filter between macroblocks weights the
// step across the edge by 27, 18 and 9 in 16 bits, from the step plus 128,
// so that a logical shift does the rounding down: (27*(w+128)+63)>>7 is
// (27*w+63)>>7 plus 27, exactly.

func vp8Rows(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	if !Vector() {
		vp8RowsScalar(a, b, o, stride, kind, lim)
		return
	}
	var v [8]archsimd.Uint8x16
	from, to := 0, 7 // the samples read: the simple filter reads only p1 to q1
	if kind == VP8Simple {
		from, to = 2, 5
	}
	for k := from; k <= to; k++ {
		v[k] = halves(a, b, o+(k-4)*stride)
	}
	first, last := vp8Reach(kind)
	if vp8Lines(&v, kind, lim) {
		for k := first; k <= last; k++ {
			putHalves(a, b, o+(k-4)*stride, v[k])
		}
	}
}

func vp8Columns(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	if !Vector() {
		vp8ColumnsScalar(a, b, o, stride, kind, lim)
		return
	}
	var t [16 * 16]byte
	turnIn(&t, 4, a[o-4:], b[o-4:], stride)
	var v [8]archsimd.Uint8x16
	for k := range v {
		v[k] = edgeLoad(t[:], (4+k)*16)
	}
	if vp8Lines(&v, kind, lim) {
		for k := range v {
			edgeStore(t[:], (4+k)*16, v[k])
		}
		turnOut(a[o-4:], b[o-4:], stride, &t, 4)
	}
}

// vp8Reach gives the first and the last of the samples p3 (0) to q3 (7)
// that a filter changes.
func vp8Reach(kind VP8Edge) (first, last int) {
	switch kind {
	case VP8Simple:
		return 3, 4
	case VP8Inner:
		return 2, 5
	}
	return 1, 6
}

// vp8Lines filters sixteen lines whose samples across the edge are v[0] to
// v[7], p3 to q3, in place. It reports whether it changed any; the samples
// a filter does not read are not looked at.
func vp8Lines(v *[8]archsimd.Uint8x16, kind VP8Edge, lim *EdgeLimits) bool {
	p2, p1, p0, q0, q1, q2 := v[1], v[2], v[3], v[4], v[5], v[6]
	var zero archsimd.Uint8x16
	one := archsimd.BroadcastUint8x16(1)

	// Whether the line is filtered at all.
	jump := apart(p0, q0)
	jump = jump.AddSaturated(jump).AddSaturated(apart(p1, q1).SubSaturated(one).Average(zero)) // the last one halved, rounded down
	off := jump.SubSaturated(archsimd.BroadcastUint8x16(lim.Across))
	step := apart(p1, p0).Max(apart(q1, q0))
	if kind != VP8Simple {
		most := step.Max(apart(v[0], p2)).Max(apart(p2, p1)).Max(apart(q2, q1)).Max(apart(v[7], q2))
		off = off.Or(most.SubSaturated(archsimd.BroadcastUint8x16(lim.Limit)))
	}
	if !anyZero(off) {
		return false
	}
	in := off.Equal(zero)

	// The narrow filter, which changes the two samples at the edge, and
	// the two beyond them in the inner filter where the picture has no
	// edge of its own: the step across, with that next to it unless so.
	sign := archsimd.BroadcastUint8x16(0x80)
	sp1, sp0 := p1.Xor(sign).BitsToInt8(), p0.Xor(sign).BitsToInt8()
	sq0, sq1 := q0.Xor(sign).BitsToInt8(), q1.Xor(sign).BitsToInt8()
	f := sp1.SubSaturated(sq1)
	var even archsimd.Mask8x16 // no detail next to the edge
	if kind != VP8Simple {
		even = step.SubSaturated(archsimd.BroadcastUint8x16(lim.Thresh)).Equal(zero)
	}
	if kind == VP8Inner {
		f = archsimd.Int8x16{}.IfElse(even, f)
	}
	d := sq0.SubSaturated(sp0)
	f = f.AddSaturated(d).AddSaturated(d).AddSaturated(d).Masked(in)
	f1 := sdiv8(f.AddSaturated(archsimd.BroadcastInt8x16(4)))
	f2 := sdiv8(f.AddSaturated(archsimd.BroadcastInt8x16(3)))
	r0 := sp0.AddSaturated(f2).ToBits().Xor(sign)
	t0 := sq0.SubSaturated(f1).ToBits().Xor(sign)
	switch kind {
	case VP8Inner:
		f3 := f1.ToBits().Xor(sign).Average(sign).Xor(sign).BitsToInt8().Masked(even) // (f1+1)/2, rounded down
		v[2] = sp1.AddSaturated(f3).ToBits().Xor(sign)
		v[5] = sq1.SubSaturated(f3).ToBits().Xor(sign)
	case VP8Macro:
		// Where the picture has no edge of its own, three samples a side
		// change by the step across weighted.
		w := f.ToBits().Xor(sign)
		wa, wb := widenA(w), widenB(w)
		round := archsimd.BroadcastUint16x8(63)
		k27, k18, k9 := archsimd.BroadcastUint16x8(27), archsimd.BroadcastUint16x8(18), archsimd.BroadcastUint16x8(9)
		a27 := joinAB(wa.Mul(k27).Add(round).ShiftAllRight(7), wb.Mul(k27).Add(round).ShiftAllRight(7)).
			Sub(archsimd.BroadcastUint8x16(27)).BitsToInt8()
		a18 := joinAB(wa.Mul(k18).Add(round).ShiftAllRight(7), wb.Mul(k18).Add(round).ShiftAllRight(7)).
			Sub(archsimd.BroadcastUint8x16(18)).BitsToInt8()
		a9 := joinAB(wa.Mul(k9).Add(round).ShiftAllRight(7), wb.Mul(k9).Add(round).ShiftAllRight(7)).
			Sub(archsimd.BroadcastUint8x16(9)).BitsToInt8()
		sp2, sq2 := p2.Xor(sign).BitsToInt8(), q2.Xor(sign).BitsToInt8()
		r0 = sp0.AddSaturated(a27).ToBits().Xor(sign).IfElse(even, r0)
		t0 = sq0.SubSaturated(a27).ToBits().Xor(sign).IfElse(even, t0)
		v[2] = sp1.AddSaturated(a18).ToBits().Xor(sign).IfElse(even, p1)
		v[5] = sq1.SubSaturated(a18).ToBits().Xor(sign).IfElse(even, q1)
		v[1] = sp2.AddSaturated(a9).ToBits().Xor(sign).IfElse(even, p2)
		v[6] = sq2.SubSaturated(a9).ToBits().Xor(sign).IfElse(even, q2)
	}
	v[3], v[4] = r0, t0
	return true
}
