//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func vp8Rows(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	vp8RowsScalar(a, b, o, stride, kind, lim)
}

func vp8Columns(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	vp8ColumnsScalar(a, b, o, stride, kind, lim)
}
