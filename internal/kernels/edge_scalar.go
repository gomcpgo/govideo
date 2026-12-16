//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func smoothRows(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	smoothRowsScalar(pix, o, stride, n, width, lim)
}

func smoothColumns(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	smoothColumnsScalar(pix, o, stride, n, width, lim)
}
