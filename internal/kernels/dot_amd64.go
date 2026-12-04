//go:build goexperiment.simd && !purego

package kernels

import "simd/archsimd"

// add8 adds the products of eight samples and their weights to eight sums:
// a multiplication and then an addition, each rounded, as the scalar code
// does them (no fused multiply-add).
func add8(s archsimd.Float32x8, x, w *[8]float32) archsimd.Float32x8 {
	return s.Add(archsimd.LoadFloat32x8Array(x).Mul(archsimd.LoadFloat32x8Array(w)))
}

// mul8 is the products of eight samples and eight weights already loaded.
func mul8(x *[8]float32, w archsimd.Float32x8) archsimd.Float32x8 {
	return archsimd.LoadFloat32x8Array(x).Mul(w)
}

// tailFrom and tailKeep turn the products of the last eight samples of a
// row into the products of its last n, n under eight, in the first n
// places of a vector with zeros after them: read at 8-n, tailFrom says
// which product goes to each place and tailKeep which places are kept.
var (
	tailFrom = [16]uint32{0, 1, 2, 3, 4, 5, 6, 7, 0, 1, 2, 3, 4, 5, 6, 7}
	tailKeep = [16]int32{-1, -1, -1, -1, -1, -1, -1, -1, 0, 0, 0, 0, 0, 0, 0, 0}
)

// tail holds what the samples left over after the last whole eight are
// placed with: see left8.
type tail struct {
	from archsimd.Uint32x8
	keep archsimd.Int32x8
}

// tailOf is the tail of a row with n samples left over, n from 1 to 7.
func tailOf(n int) tail {
	at := (8 - n) & 7
	return tail{
		from: archsimd.LoadUint32x8Array((*[8]uint32)(tailFrom[at:])),
		keep: archsimd.LoadInt32x8Array((*[8]int32)(tailKeep[at:])),
	}
}

// left8 is the products of the samples left over, from the products p of a
// row's last eight samples: each is the same number wherever it is worked
// out, so the ones left over are moved to the first places and the rest,
// which the sums already have, are made zero. A zero added to a sum leaves
// it as it is: a sum starts at +0, so it is never -0.
//
// The last eight are read where they lie, some of them a second time. The
// samples left over were once copied to an array of eight and that loaded
// whole; a load of 32 bytes just stored four at a time waits for the
// stores, and on an Intel processor that wait made a filter of 68 weights
// slower than the scalar code (SPEC §14.1).
func left8(p archsimd.Float32x8, t tail) archsimd.Float32x8 {
	return p.Permute(t.from).AsInt32x8().And(t.keep).AsFloat32x8()
}

// sum8 adds up the eight partial sums of a dot product in the order Dot
// states.
func sum8(s archsimd.Float32x8) float32 {
	h := s.GetLo().Add(s.GetHi())
	p := h.ConcatAddPairs(h)
	return p.GetElem(0) + p.GetElem(1)
}

// dot is Dot with AVX: the eight partial sums are one vector. The slices
// are shortened as they are read, 32 samples at a time while there are as
// many, which keeps the checks of a loop with an index out of it. Fewer
// than eight samples in all are left to the scalar code.
func dot(x, w []float32) float32 {
	if !hasAVX2 || len(w) < 8 {
		return dotScalar(x, w)
	}
	x = x[:len(w)]
	xe, we := (*[8]float32)(x[len(x)-8:]), (*[8]float32)(w[len(w)-8:])
	var s archsimd.Float32x8
	for len(w) >= 32 && len(x) >= 32 {
		xs, ws := (*[32]float32)(x), (*[32]float32)(w)
		s = add8(s, (*[8]float32)(xs[0:]), (*[8]float32)(ws[0:]))
		s = add8(s, (*[8]float32)(xs[8:]), (*[8]float32)(ws[8:]))
		s = add8(s, (*[8]float32)(xs[16:]), (*[8]float32)(ws[16:]))
		s = add8(s, (*[8]float32)(xs[24:]), (*[8]float32)(ws[24:]))
		x, w = x[32:], w[32:]
	}
	for len(w) >= 8 && len(x) >= 8 {
		s = add8(s, (*[8]float32)(x), (*[8]float32)(w))
		x, w = x[8:], w[8:]
	}
	if len(w) > 0 {
		s = s.Add(left8(mul8(xe, archsimd.LoadFloat32x8Array(we)), tailOf(len(w))))
	}
	r := sum8(s)
	archsimd.ClearAVXUpperBits()
	return r
}

// dot2 is Dot2 with AVX: each set of weights is loaded once for the two
// rows.
func dot2(x0, x1, w []float32) (float32, float32) {
	if !hasAVX2 || len(w) < 8 {
		return dot2Scalar(x0, x1, w)
	}
	x0, x1 = x0[:len(w)], x1[:len(w)]
	pe, qe, we := (*[8]float32)(x0[len(x0)-8:]), (*[8]float32)(x1[len(x1)-8:]), (*[8]float32)(w[len(w)-8:])
	var s0, s1 archsimd.Float32x8
	for len(w) >= 16 && len(x0) >= 16 && len(x1) >= 16 {
		p, q, ws := (*[16]float32)(x0), (*[16]float32)(x1), (*[16]float32)(w)
		wa := archsimd.LoadFloat32x8Array((*[8]float32)(ws[0:]))
		wb := archsimd.LoadFloat32x8Array((*[8]float32)(ws[8:]))
		s0 = s0.Add(mul8((*[8]float32)(p[0:]), wa))
		s1 = s1.Add(mul8((*[8]float32)(q[0:]), wa))
		s0 = s0.Add(mul8((*[8]float32)(p[8:]), wb))
		s1 = s1.Add(mul8((*[8]float32)(q[8:]), wb))
		x0, x1, w = x0[16:], x1[16:], w[16:]
	}
	if len(w) >= 8 && len(x0) >= 8 && len(x1) >= 8 {
		wa := archsimd.LoadFloat32x8Array((*[8]float32)(w))
		s0 = s0.Add(mul8((*[8]float32)(x0), wa))
		s1 = s1.Add(mul8((*[8]float32)(x1), wa))
		x0, x1, w = x0[8:], x1[8:], w[8:]
	}
	if len(w) > 0 {
		wa, t := archsimd.LoadFloat32x8Array(we), tailOf(len(w))
		s0 = s0.Add(left8(mul8(pe, wa), t))
		s1 = s1.Add(left8(mul8(qe, wa), t))
	}
	l, r := sum8(s0), sum8(s1)
	archsimd.ClearAVXUpperBits()
	return l, r
}
