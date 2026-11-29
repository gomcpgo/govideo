//go:build goexperiment.simd && !purego

package kernels

import "testing"

// TestColorWithoutAVX2 runs the colour kernels as a processor without AVX2
// would: they must fall back whole.
func TestColorWithoutAVX2(t *testing.T) {
	defer func(v bool) { hasAVX2 = v }(hasAVX2)
	hasAVX2 = false
	TestColorRows(t)
	TestRGBToYUVExactEndpoints(t)
	TestYUVConvIdentity(t)
}
