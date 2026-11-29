package process

import (
	"image/color"
	"math"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/kernels"
)

// FitMode selects how a frame is fitted to the output canvas.
type FitMode int

const (
	// Contain scales the frame to fit inside the canvas and pads the rest
	// with the background colour (letterbox/pillarbox).
	Contain FitMode = iota
	// Cover scales the frame to fill the canvas and crops the overflow.
	Cover
	// Stretch scales the frame to the canvas, ignoring aspect ratio.
	Stretch
)

// resampleFilter is a per-output-sample FIR filter bank.
type resampleFilter struct {
	start []int32
	w     []int16
	taps  int
}

// catmullRom is the bicubic kernel with a = -0.5.
func catmullRom(t float64) float64 {
	t = math.Abs(t)
	switch {
	case t < 1:
		return (1.5*t-2.5)*t*t + 1
	case t < 2:
		return ((-0.5*t+2.5)*t-4)*t + 2
	}
	return 0
}

// makeFilter builds a bicubic filter from srcN to dstN samples. When
// downscaling the kernel is widened by the scale factor so it also
// low-passes (no aliasing). Weights for each output sum to exactly
// 1<<kernels.FilterShift, so flat areas are preserved bit-exactly.
func makeFilter(srcN, dstN int) resampleFilter {
	return makeFilterAt(srcN, 0, dstN, 0, float64(dstN))
}

// makeFilterAt is makeFilter for a picture that need not start or end on a
// whole output sample: the srcN source samples are spread over size output
// samples from position off, and the filter is built for the output samples
// d0 to d1-1 (its entry i is output sample d0+i). Past either end of the
// source the edge sample is repeated.
func makeFilterAt(srcN, d0, d1 int, off, size float64) resampleFilter {
	dstN := d1 - d0
	ratio := float64(srcN) / size
	scale := math.Max(1, ratio)
	support := 2 * scale
	// The kernel is zero from support outwards, so no more source samples
	// than this can have a weight, wherever the centre falls.
	taps := int(math.Ceil(2 * support))
	eff := taps
	if eff > srcN {
		eff = srcN
	}
	f := resampleFilter{start: make([]int32, dstN), w: make([]int16, dstN*eff), taps: eff}
	tmp := make([]float64, eff)
	const one = 1 << kernels.FilterShift
	for i := 0; i < dstN; i++ {
		center := (float64(d0+i)+0.5-off)*ratio - 0.5
		left := int(math.Ceil(center - support))
		start := left
		if start > srcN-eff {
			start = srcN - eff
		}
		if start < 0 {
			start = 0
		}
		for k := range tmp {
			tmp[k] = 0
		}
		var sum float64
		for j := left; j < left+taps; j++ {
			wgt := catmullRom((float64(j) - center) / scale)
			if wgt == 0 {
				continue
			}
			idx := j
			if idx < 0 {
				idx = 0
			} else if idx > srcN-1 {
				idx = srcN - 1
			}
			tmp[idx-start] += wgt
			sum += wgt
		}
		ws := f.w[i*eff : (i+1)*eff]
		total, best := 0, 0
		for k, v := range tmp {
			q := int(math.Round(v / sum * one))
			ws[k] = int16(q)
			total += q
			if q > int(ws[best]) {
				best = k
			}
		}
		ws[best] += int16(one - total)
		f.start[i] = int32(start)
	}
	return f
}

// Fitter is Fit for a run of pictures, as the frames of a clip are: it
// writes to a frame the caller hands back, and keeps its working memory and
// its filters between calls, so that fitting a picture allocates nothing
// once the first of its size has been fitted. The zero value is ready to
// use; a Fitter must not be used by two goroutines at once.
type Fitter struct {
	conv    *codec.VideoFrame // a picture of another matrix or range, converted
	mid     []byte
	acc     []int32
	filters []fitFilter
	oldest  int
}

// fitFilter is a filter a Fitter keeps: the one for the output samples d0
// to d1-1 of srcN samples scaled to dstN.
type fitFilter struct {
	srcN, d0, d1, dstN int
	f                  resampleFilter
}

// filter returns the filter for the output samples d0 to d1-1 of srcN
// samples scaled to dstN: its entry i is that of makeFilter(srcN, dstN) for
// the sample d0+i. The last few made are kept; a picture needs four (each
// axis, of luma and of chroma).
func (ft *Fitter) filter(srcN, d0, d1, dstN int) resampleFilter {
	for i := range ft.filters {
		if c := &ft.filters[i]; c.srcN == srcN && c.d0 == d0 && c.d1 == d1 && c.dstN == dstN {
			return c.f
		}
	}
	c := fitFilter{srcN, d0, d1, dstN, makeFilterAt(srcN, d0, d1, 0, float64(dstN))}
	const keep = 8
	if len(ft.filters) < keep {
		ft.filters = append(ft.filters, c)
	} else {
		ft.filters[ft.oldest] = c
		ft.oldest = (ft.oldest + 1) % keep
	}
	return c.f
}

// plane scales the sw×sh plane src to tw×th and writes the w×h samples of
// the result from (sx, sy) to dst at (dx, dy). Only what those samples need
// is computed: a picture that is cropped is not scaled whole.
func (ft *Fitter) plane(dst []byte, dstride, dx, dy, w, h int, src []byte, sstride, sw, sh, tw, th, sx, sy int) {
	if w <= 0 || h <= 0 || sw <= 0 || sh <= 0 {
		return
	}
	// The source rows the result is made from.
	var fv resampleFilter
	r0, r1 := sy, sy+h
	if sh != th {
		fv = ft.filter(sh, sy, sy+h, th)
		r0, r1 = int(fv.start[0]), int(fv.start[h-1])+fv.taps
	}
	// Horizontal pass over those rows, into a plane w wide; or, where the
	// width stays, the rows themselves from column sx.
	var mid []byte
	var mstride int
	if sw != tw {
		fh := ft.filter(sw, sx, sx+w, tw)
		n := w * (r1 - r0)
		if cap(ft.mid) < n {
			ft.mid = make([]byte, n)
		}
		mid, mstride = ft.mid[:n], w
		for r := r0; r < r1; r++ {
			kernels.ResampleH(mid[(r-r0)*w:(r-r0+1)*w], src[r*sstride:r*sstride+sw], fh.start, fh.w, fh.taps)
		}
	} else {
		mid, mstride = src[r0*sstride+sx:], sstride
	}
	if sh == th {
		for j := 0; j < h; j++ {
			copy(dst[(dy+j)*dstride+dx:(dy+j)*dstride+dx+w], mid[j*mstride:j*mstride+w])
		}
		return
	}
	if cap(ft.acc) < w {
		ft.acc = make([]int32, w)
	}
	for j := 0; j < h; j++ {
		kernels.ResampleV(dst[(dy+j)*dstride+dx:(dy+j)*dstride+dx+w], mid, mstride, w, int(fv.start[j])-r0,
			fv.w[j*fv.taps:(j+1)*fv.taps], ft.acc)
	}
}

// Scale resamples a frame to w×h with a separable bicubic filter (widened
// when downscaling). The result is always a new frame.
func Scale(f *codec.VideoFrame, w, h int) *codec.VideoFrame {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	cw, ch := (w+1)/2, (h+1)/2
	scw, sch := f.ChromaSize()
	out := &codec.VideoFrame{
		Width: w, Height: h, YStride: w, CStride: cw,
		Matrix: f.Matrix, FullRange: f.FullRange,
		Y: make([]byte, w*h), Cb: make([]byte, cw*ch), Cr: make([]byte, cw*ch),
	}
	var ft Fitter
	ft.plane(out.Y, w, 0, 0, w, h, f.Y, f.YStride, f.Width, f.Height, w, h, 0, 0)
	ft.plane(out.Cb, cw, 0, 0, cw, ch, f.Cb, f.CStride, scw, sch, cw, ch, 0, 0)
	ft.plane(out.Cr, cw, 0, 0, cw, ch, f.Cr, f.CStride, scw, sch, cw, ch, 0, 0)
	return out
}

// fill sets every byte of s to v, at the speed of a copy.
func fill(s []byte, v byte) {
	if len(s) == 0 {
		return
	}
	s[0] = v
	for n := 1; n < len(s); n *= 2 {
		copy(s[n:], s[:n])
	}
}

func fillFrame(f *codec.VideoFrame, y, cb, cr byte) {
	fill(f.Y, y)
	fill(f.Cb, cb)
	fill(f.Cr, cr)
}

// Fit places a frame on a canvasW×canvasH canvas (square pixels assumed).
// The input is converted to BT.709 limited range first, and the result is
// always a new frame of exactly the canvas size in that format. A nil bg
// means black. For one picture after another, a Fitter does the same
// without the new frame.
func Fit(f *codec.VideoFrame, canvasW, canvasH int, mode FitMode, bg color.Color) *codec.VideoFrame {
	var ft Fitter
	return ft.Fit(nil, f, canvasW, canvasH, mode, bg)
}

// Fit is the function Fit writing its result to into, which is reused when
// it is large enough (it may be nil, but must not be f), and returned. What
// into held is lost.
//
// The picture is scaled straight into its place on the canvas. Of a picture
// that Cover crops, only what shows is computed; and the canvas is filled
// with the background only where a picture leaves some of it bare.
func (ft *Fitter) Fit(into, f *codec.VideoFrame, canvasW, canvasH int, mode FitMode, bg color.Color) *codec.VideoFrame {
	canvasW, canvasH = max(canvasW, 0), max(canvasH, 0)
	into = into.Reuse(canvasW, canvasH)
	by, bcb, bcr := colorTo709(bg)
	if f == nil || f.Width <= 0 || f.Height <= 0 || canvasW == 0 || canvasH == 0 {
		fillFrame(into, by, bcb, bcr)
		return into
	}
	f = convertKeeping(&ft.conv, f)
	// The picture is scaled to tw×th; the w×h samples of that from (sx, sy)
	// go to (dx, dy) of the canvas. The offsets are even, so that the 4:2:0
	// chroma planes line up.
	tw, th := canvasW, canvasH
	var sx, sy, dx, dy int
	w, h := canvasW, canvasH
	rx := float64(canvasW) / float64(f.Width)
	ry := float64(canvasH) / float64(f.Height)
	switch mode {
	case Stretch:
	case Cover:
		s := math.Max(rx, ry)
		tw = max(canvasW, int(math.Round(float64(f.Width)*s)))
		th = max(canvasH, int(math.Round(float64(f.Height)*s)))
		sx, sy = ((tw-canvasW)/2)&^1, ((th-canvasH)/2)&^1
	default:
		s := math.Min(rx, ry)
		fitDim := func(src, canvas int) int {
			d := int(math.Round(float64(src) * s))
			d = max(1, min(d, canvas))
			// An odd picture size inside a larger canvas would share its last
			// chroma sample with the padding; round up to even to avoid a fringe.
			if d < canvas && d&1 == 1 {
				d++
			}
			return d
		}
		tw, th = fitDim(f.Width, canvasW), fitDim(f.Height, canvasH)
		dx, dy = ((canvasW-tw)/2)&^1, ((canvasH-th)/2)&^1
		w, h = tw, th
	}
	// The chroma planes hold one sample for two luma samples each way, and
	// one more than half when a size is odd.
	dcw, dch := into.ChromaSize()
	scw, sch := f.ChromaSize()
	tcw, tch := (tw+1)/2, (th+1)/2
	cdx, cdy, csx, csy := dx/2, dy/2, sx/2, sy/2
	cw := min((w+1)/2, dcw-cdx, tcw-csx)
	ch := min((h+1)/2, dch-cdy, tch-csy)
	if w != canvasW || h != canvasH || cw != dcw || ch != dch {
		fillFrame(into, by, bcb, bcr)
	}
	ft.plane(into.Y, into.YStride, dx, dy, w, h, f.Y, f.YStride, f.Width, f.Height, tw, th, sx, sy)
	ft.plane(into.Cb, into.CStride, cdx, cdy, cw, ch, f.Cb, f.CStride, scw, sch, tcw, tch, csx, csy)
	ft.plane(into.Cr, into.CStride, cdx, cdy, cw, ch, f.Cr, f.CStride, scw, sch, tcw, tch, csx, csy)
	return into
}
