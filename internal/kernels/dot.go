package kernels

// Dot returns the sum of the products x[k]*w[k] over the length of w: one
// output sample of a filter, from the samples under it and its weights. x
// must be at least as long as w.
//
// The order of the arithmetic is fixed, so that every build gives the same
// sample (SPEC §14.1). Each product is rounded to float32 before it is
// added (never fused with the addition). There are eight partial sums:
// product k is added to sum k mod 8, in order of k. The sums are then added
// as ((s0+s4) + (s1+s5)) + ((s2+s6) + (s3+s7)).
func Dot(x, w []float32) float32 { return dot(x, w) }

// Dot2 is Dot for two rows of samples under one set of weights: the two
// channels of stereo sound. Each result is what Dot gives.
func Dot2(x0, x1, w []float32) (float32, float32) { return dot2(x0, x1, w) }

// dotScalar is Dot in plain Go. The conversions are what keeps a compiler
// from fusing a product with its addition, which arm64's would.
func dotScalar(x, w []float32) float32 {
	x = x[:len(w)]
	var s0, s1, s2, s3, s4, s5, s6, s7 float32
	for len(w) >= 8 && len(x) >= 8 {
		xs, ws := (*[8]float32)(x), (*[8]float32)(w)
		s0 += float32(xs[0] * ws[0])
		s1 += float32(xs[1] * ws[1])
		s2 += float32(xs[2] * ws[2])
		s3 += float32(xs[3] * ws[3])
		s4 += float32(xs[4] * ws[4])
		s5 += float32(xs[5] * ws[5])
		s6 += float32(xs[6] * ws[6])
		s7 += float32(xs[7] * ws[7])
		x, w = x[8:], w[8:]
	}
	// The products left over go to the first sums.
	xs, ws := x[:len(w)], w
	switch len(ws) {
	case 7:
		s6 += float32(xs[6] * ws[6])
		fallthrough
	case 6:
		s5 += float32(xs[5] * ws[5])
		fallthrough
	case 5:
		s4 += float32(xs[4] * ws[4])
		fallthrough
	case 4:
		s3 += float32(xs[3] * ws[3])
		fallthrough
	case 3:
		s2 += float32(xs[2] * ws[2])
		fallthrough
	case 2:
		s1 += float32(xs[1] * ws[1])
		fallthrough
	case 1:
		s0 += float32(xs[0] * ws[0])
	}
	return ((s0 + s4) + (s1 + s5)) + ((s2 + s6) + (s3 + s7))
}

// dot2Scalar is Dot2 in plain Go.
func dot2Scalar(x0, x1, w []float32) (float32, float32) {
	return dotScalar(x0, w), dotScalar(x1, w)
}
