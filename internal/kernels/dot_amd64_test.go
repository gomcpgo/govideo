//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestDotWithoutAVX2 runs the dot products as a processor without AVX2
// would: the kernels must fall back whole.
func TestDotWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestDotMatchesScalar(t)
}
