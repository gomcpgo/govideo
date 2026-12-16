//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestEightTapWithoutAVX2 runs the filter as a processor without AVX2
// would: the kernel must fall back whole.
func TestEightTapWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestEightTapMatchesScalar(t)
}
