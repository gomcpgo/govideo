//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestSmoothWithoutAVX2 runs the loop filter as a processor without AVX2
// would: the kernels must fall back whole.
func TestSmoothWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestSmoothMatchesScalar(t)
}

// TestVP8EdgeWithoutAVX2 is the same for the loop filter of VP8.
func TestVP8EdgeWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestVP8EdgeMatchesScalar(t)
}
