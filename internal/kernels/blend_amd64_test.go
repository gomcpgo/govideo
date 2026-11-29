//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestBlendWithoutAVX2 runs the blends as a processor without AVX2 would:
// the kernels must fall back whole.
func TestBlendWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestBlendRows(t)
	TestBlend(t)
}
