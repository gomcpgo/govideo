//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func rgbaToYRow(dst []byte, rgba []byte, n int, c *RGBToYUV) { rgbaToYRowScalar(dst, rgba, n, c) }

func rgbaToCbCrRow(dstCb, dstCr []byte, row0, row1 []byte, w int, c *RGBToYUV) {
	rgbaToCbCrRowScalar(dstCb, dstCr, row0, row1, w, c)
}

func yuvToRGBARow(dst []byte, y, cb, cr []byte, n int, c *YUVToRGB) {
	yuvToRGBARowScalar(dst, y, cb, cr, n, c)
}

func convertLumaRow(dst, y, cb, cr []byte, n int, c *YUVConv) {
	convertLumaRowScalar(dst, y, cb, cr, n, c)
}

func convertChromaRow(dstCb, dstCr, cb, cr []byte, n int, c *YUVConv) {
	convertChromaRowScalar(dstCb, dstCr, cb, cr, n, c)
}
