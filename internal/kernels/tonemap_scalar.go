//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func toneLight(r, g, b []float32, y, cb, cr []uint16, t *ToneMap) {
	toneLightScalar(r, g, b, y, cb, cr, t)
}

func toneDisplay(r, g, b []float32, t *ToneMap) { toneDisplayScalar(r, g, b, t) }

func toneGain(r, g, b []float32, t *ToneMap) { toneGainScalar(r, g, b, t) }

func toneEncode(dstY []byte, pb, pr []float32, r, g, b []float32, t *ToneMap) {
	toneEncodeScalar(dstY, pb, pr, r, g, b, t)
}

func toneMapChromaRow(dstCb, dstCr []byte, pb0, pr0, pb1, pr1 []float32, w int) {
	toneMapChromaRowScalar(dstCb, dstCr, pb0, pr0, pb1, pr1, w)
}
