package process

import (
	"image/color"
	"math"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/kernels"
)

// FitSize returns the size, in canvas pixels, at which Fit shows a srcW×srcH
// picture on a canvasW×canvasH canvas in the given mode, before any
// rounding to whole pixels: the whole picture inside the canvas for Contain,
// the canvas inside the picture for Cover, the canvas itself for Stretch.
func FitSize(srcW, srcH, canvasW, canvasH int, mode FitMode) (w, h float64) {
	if srcW <= 0 || srcH <= 0 {
		return 0, 0
	}
	rx := float64(canvasW) / float64(srcW)
	ry := float64(canvasH) / float64(srcH)
	switch mode {
	case Stretch:
		return float64(canvasW), float64(canvasH)
	case Cover:
		rx = math.Max(rx, ry)
	default:
		rx = math.Min(rx, ry)
	}
	return float64(srcW) * rx, float64(srcH) * rx
}

// Placer draws pictures on a canvas at positions and sizes that need not be
// whole pixels. That is what a picture in slow motion across the canvas
// needs (pan and zoom over a still): placed on whole pixels it would move
// in visible steps. A Placer keeps its working memory between calls and
// shares the rows of a picture out among the processors, as a Fitter does;
// the zero value is ready to use, and it must not be used by two goroutines
// at once.
type Placer struct {
	conv *codec.VideoFrame // a picture of another matrix or range, converted
	s    *scaler
}

// Place draws f on a canvasW×canvasH canvas of colour bg (nil is black),
// scaled to w×h canvas pixels with its top left corner at (x, y). The
// picture may lie partly or wholly outside the canvas; what the canvas does
// not show of it is not computed.
//
// The picture is resampled with the bicubic filter Scale uses, positioned
// to a fraction of a pixel. Where an edge of the picture falls inside a
// pixel, that pixel is mixed with the background in proportion, so a moving
// edge moves smoothly too. f is converted to BT.709 limited range first;
// the result is written to into, which is reused when it is large enough
// (it may be nil, but must not be f), and returned.
func (p *Placer) Place(into, f *codec.VideoFrame, canvasW, canvasH int, x, y, w, h float64, bg color.Color) *codec.VideoFrame {
	canvasW, canvasH = max(canvasW, 0), max(canvasH, 0)
	into = into.Reuse(canvasW, canvasH)
	by, bcb, bcr := colorTo709(bg)
	fillFrame(into, by, bcb, bcr)
	if f == nil || f.Width <= 0 || f.Height <= 0 || !(w > 0) || !(h > 0) ||
		math.IsInf(w, 0) || math.IsInf(h, 0) || math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return into
	}
	f = convertKeeping(&p.conv, f)
	if p.s == nil {
		p.s = new(scaler)
	}
	// The chroma planes hold one sample for two luma samples each way, and
	// one more than half when the size is odd; they cover that much more of
	// the canvas.
	cw, ch := into.ChromaSize()
	scw, sch := f.ChromaSize()
	cwf := w * float64(2*scw) / float64(f.Width) / 2
	chf := h * float64(2*sch) / float64(f.Height) / 2
	planes := [3]placed{
		{into.Y, into.YStride, canvasW, canvasH, x, y, w, h, by},
		{into.Cb, into.CStride, cw, ch, x / 2, y / 2, cwf, chf, bcb},
		{into.Cr, into.CStride, cw, ch, x / 2, y / 2, cwf, chf, bcr},
	}
	p.scale(&planes[0], f.Y, f.YStride, f.Width, f.Height)
	p.scale(&planes[1], f.Cb, f.CStride, scw, sch)
	p.scale(&planes[2], f.Cr, f.CStride, scw, sch)
	p.s.run()
	for i := range planes {
		planes[i].edges()
	}
	return into
}

// span returns the output samples d0 to d1-1 that a picture from off to
// off+size touches on an axis of n samples.
func span(off, size float64, n int) (d0, d1 int) {
	lo, hi := math.Floor(off), math.Ceil(off+size)
	if lo >= float64(n) || hi <= 0 {
		return 0, 0
	}
	return int(math.Max(lo, 0)), int(math.Min(hi, float64(n)))
}

// cover returns how much of output sample d a picture from off to off+size
// covers, from 0 to 1.
func cover(d int, off, size float64) float64 {
	return math.Max(0, math.Min(float64(d+1), off+size)-math.Max(float64(d), off))
}

// placed is one plane of a picture being placed: the picture goes over the
// w×h rectangle at (x, y) of a dw×dh plane already filled with bg.
type placed struct {
	dst        []byte
	dstride    int
	dw, dh     int
	x, y, w, h float64
	bg         byte
}

// scale takes on the scaling of the sw×sh plane src to its place in the
// plane; the scaler's run does it.
func (p *Placer) scale(pl *placed, src []byte, sstride, sw, sh int) {
	x0, x1 := span(pl.x, pl.w, pl.dw)
	y0, y1 := span(pl.y, pl.h, pl.dh)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	p.s.add(scaleJob{
		dst: pl.dst[y0*pl.dstride+x0:], dstride: pl.dstride, w: x1 - x0, h: y1 - y0,
		src: src, sstride: sstride, sw: sw,
		fh: makeFilterAt(sw, x0, x1, pl.x, pl.w), fv: makeFilterAt(sh, y0, y1, pl.y, pl.h),
	})
}

// edges mixes the rows and columns where an edge of the picture falls
// inside a pixel with the background, by the part of the pixel the picture
// covers.
func (pl *placed) edges() {
	dst, dstride, bg := pl.dst, pl.dstride, pl.bg
	x0, x1 := span(pl.x, pl.w, pl.dw)
	y0, y1 := span(pl.y, pl.h, pl.dh)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	for _, j := range [2]int{y0, y1 - 1} {
		if c := cover(j, pl.y, pl.h); c < 1 && (j == y0 || y1-1 != y0) {
			row := dst[j*dstride+x0 : j*dstride+x1]
			kernels.BlendTo(row, row, bg, blendWeight(1-c))
		}
	}
	for _, i := range [2]int{x0, x1 - 1} {
		c := cover(i, pl.x, pl.w)
		if c >= 1 || (i != x0 && x1-1 == x0) {
			continue
		}
		wgt := blendWeight(1 - c)
		for j := y0; j < y1; j++ {
			px := dst[j*dstride+i : j*dstride+i+1]
			kernels.BlendTo(px, px, bg, wgt)
		}
	}
}
