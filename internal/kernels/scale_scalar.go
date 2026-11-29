//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

// Vector reports whether vector kernels run in this program: they are
// compiled in (GOEXPERIMENT=simd, no purego tag) and the processor has what
// they need.
func Vector() bool { return false }

func resampleH(dst, src []byte, start []int32, w []int16, taps int) {
	resampleHScalar(dst, src, start, w, taps)
}

func resampleV(dst, src []byte, stride, width, start int, w []int16, acc []int32) {
	resampleVScalar(dst, src, stride, width, start, w, acc)
}
