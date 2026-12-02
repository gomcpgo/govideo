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

// part8 holds fewer than eight samples in its first places and zeros after
// them. The product of two zeros added to a sum leaves it as it is.
func part8(s []float32) (a [8]float32) {
	for i, v := range s {
		a[i&7] = v
	}
	return a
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
// many, which keeps the checks of a loop with an index out of it.
func dot(x, w []float32) float32 {
	if !hasAVX2 {
		return dotScalar(x, w)
	}
	x = x[:len(w)]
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
		xs, ws := part8(x[:len(w)]), part8(w)
		s = add8(s, &xs, &ws)
	}
	r := sum8(s)
	archsimd.ClearAVXUpperBits()
	return r
}

// dot2 is Dot2 with AVX: each set of weights is loaded once for the two
// rows.
func dot2(x0, x1, w []float32) (float32, float32) {
	if !hasAVX2 {
		return dot2Scalar(x0, x1, w)
	}
	x0, x1 = x0[:len(w)], x1[:len(w)]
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
		p, q, ws := part8(x0[:len(w)]), part8(x1[:len(w)]), part8(w)
		wa := archsimd.LoadFloat32x8Array(&ws)
		s0 = s0.Add(mul8(&p, wa))
		s1 = s1.Add(mul8(&q, wa))
	}
	l, r := sum8(s0), sum8(s1)
	archsimd.ClearAVXUpperBits()
	return l, r
}
