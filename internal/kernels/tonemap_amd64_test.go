//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestToneMapWithoutAVX2 runs the tone mapping kernels as a processor
// without AVX2 would: they must fall back whole.
func TestToneMapWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestToneMapMatchesScalar(t)
}
