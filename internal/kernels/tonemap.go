package kernels

import "math"

const (
	// ToneLinearSize is the number of pieces of ToneMap.Linear.
	ToneLinearSize = 4096
	// ToneCurveSize is the number of entries of a ToneCurve that can be
	// read: its pieces, and room after them to a power of two.
	ToneCurveSize = 1024

	// A ToneCurve has toneOctaves octaves of 1<<tonePieceBits pieces each,
	// the last of them ending at 1.
	toneOctaves   = 24
	tonePieceBits = 5
	// toneFloor is added to the place a curve is read at, so that the
	// first octave starts at zero.
	toneFloor = 1.0 / (1 << toneOctaves)
	// toneFracBits is the number of bits of a float32 below those that
	// choose a piece: the exponent and the top bits of the fraction.
	toneFracBits = 23 - tonePieceBits
	// toneBase is the bits of toneFloor above those.
	toneBase = (127 - toneOctaves) << tonePieceBits
)

// ToneCurve is a function on 0..1 as straight pieces that are narrow where
// the numbers are small, as light needs: the eye tells levels apart by their
// ratio, and these curves are steepest at black. The pieces are those of the
// float32 that is the place plus 2^-24: its exponent and the top five bits
// of its fraction choose one, and the rest of its bits are how far along it
// the place is. That is 32 pieces to each doubling from 2^-24 up to 1, the
// first 32 being even steps from zero, and finding one takes no arithmetic
// to speak of: the curves were first stored against the fourth root of the
// place, which cost two square roots a read.
//
// The table is two numbers a piece: the value at the start of piece i at
// 2i, and the rise from there to the value at its end at 2i+1. They lie
// together so that vector code loads both at once, and a mask keeps the
// place inside the table whatever it is. (Two pieces follow those that can
// be read, because that load takes four numbers.)
type ToneCurve [2*ToneCurveSize + 4]float32

// Set makes c the function f, from its values at the ends of the pieces.
func (c *ToneCurve) Set(f func(x float64) float64) {
	const pieces, octave = toneOctaves << tonePieceBits, 1 << tonePieceBits
	end := func(k int) float64 {
		return f(math.Ldexp(1+float64(k%octave)/octave, k/octave-toneOctaves) - toneFloor)
	}
	for k := range len(c) / 2 {
		// The entries after the last piece are its end, where 1 is read.
		a, b := float32(end(min(k, pieces))), float32(end(min(k+1, pieces)))
		c[2*k], c[2*k+1] = a, b-a
	}
}

// at reads the curve at x, which must be in 0..1.
func (c *ToneCurve) at(x float32) float32 {
	b := math.Float32bits(x + toneFloor)
	f := float32(int32(b&(1<<toneFracBits-1))) * (1.0 / (1 << toneFracBits))
	i := 2 * ((b>>toneFracBits - toneBase) & (ToneCurveSize - 1))
	return c[i] + float32(c[i+1]*f)
}

// ToneLinear is a function on 0..1 as ToneLinearSize straight pieces of even
// width, two numbers a piece as a ToneCurve's are.
type ToneLinear [2*ToneLinearSize + 4]float32

// Set makes c the function f, from its values at the ends of the pieces.
func (c *ToneLinear) Set(f func(x float64) float64) {
	a := float32(f(0))
	for i := range len(c) / 2 {
		b := float32(f(min(float64(i+1)/ToneLinearSize, 1)))
		c[2*i], c[2*i+1] = a, b-a
		a = b
	}
}

// at reads the function at v, which is taken into 0..1 first. The last
// piece is read at its end for the value at 1.
func (c *ToneLinear) at(v float32) float32 {
	// The comparisons are written so that a NaN, which bad input cannot
	// make here but a future caller might, falls to zero.
	if !(v > 0) {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	x := float32(v * ToneLinearSize)
	k := min(int32(x), ToneLinearSize-1)
	i := 2 * (k & (ToneLinearSize - 1))
	return c[i] + float32(c[i+1]*(x-float32(k)))
}

// ToneMap holds what ToneMapRow needs to bring a high dynamic range picture
// to a standard one: the coefficients and tables of one kind of source. The
// process package builds it, and says there what each step is for (SPEC
// §7.1).
type ToneMap struct {
	// Source Y'CbCr, samples filling 16 bits from the top, to R'G'B' in
	// 0..1: R' = (Y - YOff)*YMul + RCr*(Cr - 32768), and so on.
	YOff, YMul         float32
	RCr, GCb, GCr, BCb float32
	// Linear undoes the source's transfer function: the light of a signal
	// in 0..1, read with straight lines between ToneLinearSize+1 values.
	// For PQ that is the light of the display, as a fraction of the 1000
	// cd/m² the tone curve is laid out on, which it can pass. For HLG it is
	// the light of the scene.
	//
	// It has to be read that finely. A saturated colour has a component
	// near zero that is the difference of large ones once it is taken to
	// other primaries, and the gamma of the output is steepest at zero: an
	// error of a thousandth in the light of one component, which reading
	// the nearest entry gave, was four steps of the output there.
	Linear ToneLinear
	// M takes linear RGB of the source's primaries to linear RGB of
	// BT.709's, row by row. WR, WG and WB are the luminance of the latter.
	M          [9]float32
	WR, WG, WB float32
	// OOTF, when HLG is set, turns scene light into display light, a
	// fraction of the same 1000 cd/m²: the factor for a pixel, read at its
	// luminance.
	HLG  bool
	OOTF ToneCurve
	// Gain is the tone curve: for a pixel whose largest component of
	// display light is m, the factor that takes its components to the
	// light of a standard display, 0..1, read at m.
	Gain ToneCurve
	// Gamma encodes light for the display: the power 1/2.4.
	Gamma ToneCurve
	// R'G'B' of the result to BT.709 Y'CbCr: Y' = 16 + YR*R' + YG*G' +
	// YB*B', and the two colour differences from the unscaled luma by PbMul
	// and PrMul.
	YR, YG, YB   float32
	PbMul, PrMul float32
}

// toneBlock is the number of pixels ToneMapRow takes through one step
// before it starts the next step on them.
const toneBlock = 128

// ToneMapRow tone-maps n pixels of a row: y, with the 4:2:0 chroma rows cb
// and cr (the nearest sample is used), to BT.709 limited-range luma in dstY.
// The two colour differences of each pixel go to pb and pr, already scaled
// to chroma steps, for ToneMapChromaRow to average.
//
// For each pixel: to R'G'B', to linear light, to BT.709 primaries; a colour
// outside those is brought to their edge at its own luminance; HLG scene
// light is made display light; every component is scaled by the tone curve's
// factor for the largest of them, so that the colour keeps its hue and
// saturation and none can pass the top of the range; and the result is
// encoded for a display of gamma 2.4.
//
// That is four steps, and a block of pixels is taken through each before the
// next is begun. A pixel's way through all four is a long chain of table
// reads, each waiting for the one before, and a processor cannot look far
// enough ahead to start on the pixels behind it; a step is a short chain,
// and many pixels are in it at once (SPEC §9.1).
//
// The arithmetic is float32 and its order is fixed, as the scalar steps
// write it: every product is rounded before it is added to anything (never
// a fused multiply-add) and sums are taken from the left. The vector
// versions do the same operations on four or eight pixels at once, so every
// build gives the same bytes.
func ToneMapRow(dstY []byte, pb, pr []float32, y, cb, cr []uint16, n int, t *ToneMap) {
	dstY, pb, pr, y = dstY[:n], pb[:n], pr[:n], y[:n]
	var rs, gs, bs [toneBlock]float32
	for i := 0; i < n; i += toneBlock {
		k := min(toneBlock, n-i)
		r, g, b := rs[:k], gs[:k], bs[:k]
		toneLight(r, g, b, y[i:i+k], cb[i>>1:], cr[i>>1:], t)
		toneDisplay(r, g, b, t)
		toneGain(r, g, b, t)
		toneEncode(dstY[i:i+k], pb[i:i+k], pr[i:i+k], r, g, b, t)
	}
}

// The scalar steps are ToneMapRow in plain Go, and what it means. A float32
// conversion around a product is there to round it: without one the compiler
// may fuse the product with an addition that follows, in the same statement
// or a later one, and does on arm64.

// toneLightScalar is the first step: the samples of len(r) pixels to linear
// light in BT.709 primaries.
func toneLightScalar(r, g, b []float32, y, cb, cr []uint16, t *ToneMap) {
	g, b, y = g[:len(r)], b[:len(r)], y[:len(r)]
	for i := range r {
		c := i >> 1
		u, v := float32(cb[c])-32768, float32(cr[c])-32768
		l := float32((float32(y[i]) - t.YOff) * t.YMul)
		sr := t.Linear.at(l + float32(t.RCr*v))
		sg := t.Linear.at(l + (float32(t.GCb*u) + float32(t.GCr*v)))
		sb := t.Linear.at(l + float32(t.BCb*u))
		r[i] = float32(t.M[0]*sr) + float32(t.M[1]*sg) + float32(t.M[2]*sb)
		g[i] = float32(t.M[3]*sr) + float32(t.M[4]*sg) + float32(t.M[5]*sb)
		b[i] = float32(t.M[6]*sr) + float32(t.M[7]*sg) + float32(t.M[8]*sb)
	}
}

// toneDisplayScalar is the second step: a colour outside BT.709 to its edge,
// and HLG scene light to display light.
func toneDisplayScalar(rs, gs, bs []float32, t *ToneMap) {
	gs, bs = gs[:len(rs)], bs[:len(rs)]
	for i := range rs {
		r, g, b := rs[i], gs[i], bs[i]
		lum := max(float32(t.WR*r)+float32(t.WG*g)+float32(t.WB*b), 0)
		if lo := min(r, g, b); lo < 0 {
			// Towards the grey of the same luminance until no component
			// is negative.
			k := lum / (lum - lo)
			r, g, b = lum+float32(k*(r-lum)), lum+float32(k*(g-lum)), lum+float32(k*(b-lum))
		}
		if t.HLG {
			f := t.OOTF.at(min(lum, 1))
			r, g, b = r*f, g*f, b*f
		}
		rs[i], gs[i], bs[i] = r, g, b
	}
}

// toneGainScalar is the third step, the tone curve: display light to the
// light of a standard display.
func toneGainScalar(rs, gs, bs []float32, t *ToneMap) {
	gs, bs = gs[:len(rs)], bs[:len(rs)]
	for i := range rs {
		var gain float32
		if m := max(rs[i], gs[i], bs[i], 0); m >= 1 {
			gain = 1 / m // brighter than the curve goes: its top, in the pixel's colour
		} else {
			gain = t.Gain.at(m)
		}
		rs[i], gs[i], bs[i] = rs[i]*gain, gs[i]*gain, bs[i]*gain
	}
}

// toneEncodeScalar is the last step: light to the signal of a display of
// gamma 2.4, as luma and two colour differences.
func toneEncodeScalar(dstY []byte, pb, pr []float32, rs, gs, bs []float32, t *ToneMap) {
	pb, pr, rs, gs, bs = pb[:len(dstY)], pr[:len(dstY)], rs[:len(dstY)], gs[:len(dstY)], bs[:len(dstY)]
	for i := range dstY {
		// Rounding can leave a component a hair outside 0..1.
		r := t.Gamma.at(min(max(rs[i], 0), 1))
		g := t.Gamma.at(min(max(gs[i], 0), 1))
		b := t.Gamma.at(min(max(bs[i], 0), 1))
		luma := float32(t.YR*r) + float32(t.YG*g) + float32(t.YB*b)
		dstY[i] = clip8(int32(16.5 + luma))
		luma = float32(luma * (1.0 / 219))
		pb[i], pr[i] = (b-luma)*t.PbMul, (r-luma)*t.PrMul
	}
}

// ToneMapChromaRow makes one 4:2:0 chroma row of (w+1)/2 samples from the
// colour differences ToneMapRow gave for two rows of w pixels, by averaging
// each 2x2 block: the two of each row are added first, then the two sums.
// The second pair of rows may be the first.
func ToneMapChromaRow(dstCb, dstCr []byte, pb0, pr0, pb1, pr1 []float32, w int) {
	toneMapChromaRow(dstCb, dstCr, pb0, pr0, pb1, pr1, w)
}

func toneMapChromaRowScalar(dstCb, dstCr []byte, pb0, pr0, pb1, pr1 []float32, w int) {
	for i := range (w + 1) / 2 {
		x0 := 2 * i
		x1 := min(x0+1, w-1)
		dstCb[i] = clip8(int32(128.5 + float32(0.25*((pb0[x0]+pb0[x1])+(pb1[x0]+pb1[x1])))))
		dstCr[i] = clip8(int32(128.5 + float32(0.25*((pr0[x0]+pr0[x1])+(pr1[x0]+pr1[x1])))))
	}
}
