//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestResampleWithoutAVX2 runs the comparison with the scalar code as a
// processor without AVX2 would: the kernels must fall back whole.
func TestResampleWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestResampleMatchesScalar(t)
	TestResampleKernels(t)
}
