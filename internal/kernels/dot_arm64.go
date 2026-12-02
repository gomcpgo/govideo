//go:build goexperiment.simd && !purego

package kernels

import "simd/archsimd"

// add4 adds the products of four samples and their weights to four sums: a
// multiplication and then an addition, each rounded, as the scalar code
// does them (no fused multiply-add).
func add4(s archsimd.Float32x4, x, w *[4]float32) archsimd.Float32x4 {
	return s.Add(archsimd.LoadFloat32x4Array(x).Mul(archsimd.LoadFloat32x4Array(w)))
}

// mul4 is the products of four samples and four weights already loaded.
func mul4(x *[4]float32, w archsimd.Float32x4) archsimd.Float32x4 {
	return archsimd.LoadFloat32x4Array(x).Mul(w)
}

// part4 holds fewer than four samples in its first places and zeros after
// them. The product of two zeros added to a sum leaves it as it is.
func part4(s []float32) (a [4]float32) {
	switch len(s) {
	case 3:
		a[2] = s[2]
		fallthrough
	case 2:
		a[1] = s[1]
		fallthrough
	case 1:
		a[0] = s[0]
	}
	return a
}

// sum8 adds up the eight partial sums of a dot product, four in a and four
// in b, in the order Dot states.
func sum8(a, b archsimd.Float32x4) float32 {
	s := a.Add(b)
	p := s.ConcatAddPairs(s)
	return p.GetElem(0) + p.GetElem(1)
}

// dot is Dot with NEON: the eight partial sums are two vectors of four.
//
// The slices are shortened as they are read, 32 samples at a time while
// there are as many: with an index the loop spends more on finding and
// checking its place than on the arithmetic.
func dot(x, w []float32) float32 {
	x = x[:len(w)]
	var a, b archsimd.Float32x4
	for len(w) >= 32 && len(x) >= 32 {
		xs, ws := (*[32]float32)(x), (*[32]float32)(w)
		a = add4(a, (*[4]float32)(xs[0:]), (*[4]float32)(ws[0:]))
		b = add4(b, (*[4]float32)(xs[4:]), (*[4]float32)(ws[4:]))
		a = add4(a, (*[4]float32)(xs[8:]), (*[4]float32)(ws[8:]))
		b = add4(b, (*[4]float32)(xs[12:]), (*[4]float32)(ws[12:]))
		a = add4(a, (*[4]float32)(xs[16:]), (*[4]float32)(ws[16:]))
		b = add4(b, (*[4]float32)(xs[20:]), (*[4]float32)(ws[20:]))
		a = add4(a, (*[4]float32)(xs[24:]), (*[4]float32)(ws[24:]))
		b = add4(b, (*[4]float32)(xs[28:]), (*[4]float32)(ws[28:]))
		x, w = x[32:], w[32:]
	}
	for len(w) >= 8 && len(x) >= 8 {
		xs, ws := (*[8]float32)(x), (*[8]float32)(w)
		a = add4(a, (*[4]float32)(xs[0:]), (*[4]float32)(ws[0:]))
		b = add4(b, (*[4]float32)(xs[4:]), (*[4]float32)(ws[4:]))
		x, w = x[8:], w[8:]
	}
	// Up to seven are left: four to the first sums and the rest to the
	// next, or all to the first.
	if len(w) >= 4 && len(x) >= 4 {
		a = add4(a, (*[4]float32)(x), (*[4]float32)(w))
		if x, w = x[4:], w[4:]; len(w) > 0 {
			xs, ws := part4(x), part4(w)
			b = add4(b, &xs, &ws)
		}
	} else if len(w) > 0 {
		xs, ws := part4(x), part4(w)
		a = add4(a, &xs, &ws)
	}
	return sum8(a, b)
}

// dot2 is Dot2 with NEON: each set of weights is loaded once for the two
// rows.
func dot2(x0, x1, w []float32) (float32, float32) {
	x0, x1 = x0[:len(w)], x1[:len(w)]
	var a0, b0, a1, b1 archsimd.Float32x4
	for len(w) >= 16 && len(x0) >= 16 && len(x1) >= 16 {
		p, q, ws := (*[16]float32)(x0), (*[16]float32)(x1), (*[16]float32)(w)
		w0 := archsimd.LoadFloat32x4Array((*[4]float32)(ws[0:]))
		w1 := archsimd.LoadFloat32x4Array((*[4]float32)(ws[4:]))
		w2 := archsimd.LoadFloat32x4Array((*[4]float32)(ws[8:]))
		w3 := archsimd.LoadFloat32x4Array((*[4]float32)(ws[12:]))
		a0 = a0.Add(mul4((*[4]float32)(p[0:]), w0))
		a1 = a1.Add(mul4((*[4]float32)(q[0:]), w0))
		b0 = b0.Add(mul4((*[4]float32)(p[4:]), w1))
		b1 = b1.Add(mul4((*[4]float32)(q[4:]), w1))
		a0 = a0.Add(mul4((*[4]float32)(p[8:]), w2))
		a1 = a1.Add(mul4((*[4]float32)(q[8:]), w2))
		b0 = b0.Add(mul4((*[4]float32)(p[12:]), w3))
		b1 = b1.Add(mul4((*[4]float32)(q[12:]), w3))
		x0, x1, w = x0[16:], x1[16:], w[16:]
	}
	if len(w) >= 8 && len(x0) >= 8 && len(x1) >= 8 {
		p, q, ws := (*[8]float32)(x0), (*[8]float32)(x1), (*[8]float32)(w)
		w0 := archsimd.LoadFloat32x4Array((*[4]float32)(ws[0:]))
		w1 := archsimd.LoadFloat32x4Array((*[4]float32)(ws[4:]))
		a0 = a0.Add(mul4((*[4]float32)(p[0:]), w0))
		a1 = a1.Add(mul4((*[4]float32)(q[0:]), w0))
		b0 = b0.Add(mul4((*[4]float32)(p[4:]), w1))
		b1 = b1.Add(mul4((*[4]float32)(q[4:]), w1))
		x0, x1, w = x0[8:], x1[8:], w[8:]
	}
	if len(w) >= 4 && len(x0) >= 4 && len(x1) >= 4 {
		w0 := archsimd.LoadFloat32x4Array((*[4]float32)(w))
		a0 = a0.Add(mul4((*[4]float32)(x0), w0))
		a1 = a1.Add(mul4((*[4]float32)(x1), w0))
		if x0, x1, w = x0[4:], x1[4:], w[4:]; len(w) > 0 {
			p, q, ws := part4(x0), part4(x1), part4(w)
			w1 := archsimd.LoadFloat32x4Array(&ws)
			b0 = b0.Add(mul4(&p, w1))
			b1 = b1.Add(mul4(&q, w1))
		}
	} else if len(w) > 0 {
		p, q, ws := part4(x0), part4(x1), part4(w)
		w0 := archsimd.LoadFloat32x4Array(&ws)
		a0 = a0.Add(mul4(&p, w0))
		a1 = a1.Add(mul4(&q, w0))
	}
	return sum8(a0, b0), sum8(a1, b1)
}
