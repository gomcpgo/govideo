package process

import (
	"image"
	"math"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/kernels"
)

// This file lays a picture with transparency over the frames of a video: a
// logo, a watermark, the text of a caption (SPEC §7.9). It is done in two
// steps, so that what is done for every frame costs by the part of the
// canvas the picture covers and not by the size of the picture's file:
//
//   - A Cutout is the picture at its own size, converted once.
//   - An Overlay is a cutout scaled to its place on a canvas, once, and cut
//     down to the rectangle where it shows. Over blends that rectangle into
//     a frame.
//
// Both hold the picture premultiplied: beside each sample of colour, how
// opaque the picture is there (0 to 255), and the colour already multiplied
// by that. Scaling the two with one filter and blending afterwards is then
// exact, where scaling the colour of a picture as it is stored would let
// the colour of its transparent parts, which is anything at all, into its
// edges. The colour is Y'CbCr, BT.709 limited range, with its offsets (16,
// 128) multiplied in as the rest is: the blend is linear, so that is the
// same as blending the R'G'B' the samples stand for.

// Cutout is a picture with transparency at its own size, made ready to be
// placed on a canvas (Place). An opaque picture is a cutout too.
type Cutout struct {
	// col is the premultiplied colour, 4:2:0. alpha holds how opaque the
	// picture is: its Y plane for each luma sample, its Cb plane for each
	// chroma sample (the mean over the luma samples it stands for). They are
	// two frames so that they can be turned as frames are.
	col, alpha *codec.VideoFrame
}

// Size returns the cutout's width and height in its own pixels.
func (c *Cutout) Size() (w, h int) { return c.col.Width, c.col.Height }

// NewCutout converts an image and its transparency. The colours are
// converted as FromImage converts them; an image that Orient has turned is
// taken turned. video says that the samples of a Y'CbCr image are of
// limited range, as lossy WebP stores them, and not of the full range that
// JPEG uses and Go's image types assume (see FromVideoYCbCr).
func NewCutout(img image.Image, video bool) *Cutout {
	if o, ok := img.(*orientedImage); ok {
		c := NewCutout(o.src, video)
		c.col, c.alpha = applyOrientation(c.col, o.o), applyOrientation(c.alpha, o.o)
		return c
	}
	b := img.Bounds()
	w, h := max(b.Dx(), 0), max(b.Dy(), 0)
	cw, ch := (w+1)/2, (h+1)/2
	c := &Cutout{alpha: &codec.VideoFrame{Width: w, Height: h, YStride: w, CStride: cw,
		Y: make([]byte, w*h), Cb: make([]byte, cw*ch), Cr: make([]byte, cw*ch)}}
	if w == 0 || h == 0 {
		c.col = codec.NewVideoFrame(w, h)
		return c
	}
	switch m := img.(type) {
	case *image.YCbCr:
		c.col = convertYCbCr(m, !video)
		fill(c.alpha.Y, 255)
		fill(c.alpha.Cb, 255)
		return c
	case *image.NYCbCrA:
		c.col = convertYCbCr(&m.YCbCr, !video)
		for y := range h {
			o := m.AOffset(b.Min.X, b.Min.Y+y)
			copy(c.alpha.Y[y*w:(y+1)*w], m.A[o:o+w])
		}
		c.chromaAlpha()
		c.premultiply()
		return c
	}

	// Everything else goes through rows of premultiplied R'G'B'A, which is
	// what Go's colour interface gives.
	var row func(y int, buf []byte) []byte
	switch m := img.(type) {
	case *image.RGBA:
		row = func(y int, _ []byte) []byte {
			o := m.PixOffset(b.Min.X, b.Min.Y+y)
			return m.Pix[o : o+w*4]
		}
	case *image.NRGBA:
		row = func(y int, buf []byte) []byte {
			o := m.PixOffset(b.Min.X, b.Min.Y+y)
			src := m.Pix[o : o+w*4]
			for i := 0; i < w*4; i += 4 {
				a := uint32(src[i+3])
				if a == 255 {
					copy(buf[i:i+4], src[i:i+4])
					continue
				}
				buf[i] = byte((uint32(src[i])*a + 127) / 255)
				buf[i+1] = byte((uint32(src[i+1])*a + 127) / 255)
				buf[i+2] = byte((uint32(src[i+2])*a + 127) / 255)
				buf[i+3] = byte(a)
			}
			return buf
		}
	case *image.Paletted:
		pal := make([][4]byte, len(m.Palette))
		for i, pc := range m.Palette {
			r, g, bb, a := pc.RGBA()
			pal[i] = [4]byte{byte(r >> 8), byte(g >> 8), byte(bb >> 8), byte(a >> 8)}
		}
		row = func(y int, buf []byte) []byte {
			o := m.PixOffset(b.Min.X, b.Min.Y+y)
			for x, idx := range m.Pix[o : o+w] {
				var p [4]byte // an index past the palette is black, as image/png makes it
				p[3] = 255
				if int(idx) < len(pal) {
					p = pal[idx]
				}
				copy(buf[x*4:x*4+4], p[:])
			}
			return buf
		}
	default:
		row = func(y int, buf []byte) []byte {
			for x := range w {
				r, g, bb, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				buf[x*4], buf[x*4+1], buf[x*4+2], buf[x*4+3] = byte(r>>8), byte(g>>8), byte(bb>>8), byte(a>>8)
			}
			return buf
		}
	}

	// A premultiplied R'G'B' pixel converts to the premultiplied Y'CbCr one
	// but for the offsets, which the conversion adds whole (16, 128) where
	// they are wanted multiplied by the opacity: the difference comes off.
	var off16, off128 [256]byte
	for a := range 256 {
		off16[a] = byte((16*(255-a) + 127) / 255)
		off128[a] = byte((128*(255-a) + 127) / 255)
	}
	f := codec.NewVideoFrame(w, h)
	c.col = f
	buf0, buf1 := make([]byte, w*4), make([]byte, w*4)
	luma := func(y int, px []byte) {
		dst, al := f.Y[y*w:(y+1)*w], c.alpha.Y[y*w:(y+1)*w]
		kernels.RGBAToYRow(dst, px, w, &rgbTo709)
		for x := range dst {
			a := px[4*x+3]
			al[x] = a
			dst[x] = min(dst[x]-min(dst[x], off16[a]), a)
		}
	}
	for y := 0; y < h; y += 2 {
		r0 := row(y, buf0)
		r1 := r0
		luma(y, r0)
		if y+1 < h {
			r1 = row(y+1, buf1)
			luma(y+1, r1)
		}
		cy := y >> 1
		cb, cr, al := f.Cb[cy*cw:(cy+1)*cw], f.Cr[cy*cw:(cy+1)*cw], c.alpha.Cb[cy*cw:(cy+1)*cw]
		kernels.RGBAToCbCrRow(cb, cr, r0, r1, w, &rgbTo709)
		for x := range cb {
			x0 := 8 * x
			x1 := min(x0+4, 4*(w-1))
			a := byte((uint32(r0[x0+3]) + uint32(r0[x1+3]) + uint32(r1[x0+3]) + uint32(r1[x1+3]) + 2) / 4)
			al[x] = a
			cb[x] = min(cb[x]-min(cb[x], off128[a]), a)
			cr[x] = min(cr[x]-min(cr[x], off128[a]), a)
		}
	}
	return c
}

// chromaAlpha makes the opacity of each chroma sample from that of the luma
// samples it stands for: their mean.
func (c *Cutout) chromaAlpha() {
	al := c.alpha
	w, h := al.Width, al.Height
	cw, ch := al.ChromaSize()
	for cy := range ch {
		a0 := al.Y[cy*2*w : cy*2*w+w]
		a1 := a0
		if cy*2+1 < h {
			a1 = al.Y[(cy*2+1)*w : (cy*2+2)*w]
		}
		dst := al.Cb[cy*cw : (cy+1)*cw]
		for cx := range dst {
			x0 := cx * 2
			x1 := min(x0+1, w-1)
			dst[cx] = byte((uint32(a0[x0]) + uint32(a0[x1]) + uint32(a1[x0]) + uint32(a1[x1]) + 2) / 4)
		}
	}
}

// premultiply multiplies colour that was converted as it is stored by the
// opacity beside it.
func (c *Cutout) premultiply() {
	mul := func(p, a []byte) {
		for i, av := range a[:len(p)] {
			if av != 255 {
				p[i] = byte((uint32(p[i])*uint32(av) + 127) / 255)
			}
		}
	}
	mul(c.col.Y, c.alpha.Y)
	mul(c.col.Cb, c.alpha.Cb)
	mul(c.col.Cr, c.alpha.Cb)
}

// Overlay is a picture with transparency in its place on a canvas, ready to
// be laid over frames of that canvas's size (Over). It holds no more than
// the rectangle of the canvas where the picture shows. It is not changed by
// being used, so one may be laid over frames by several goroutines at once.
type Overlay struct {
	canvasW, canvasH int
	luma, chroma     overPlane
	pcr              []byte // the second chroma plane; chroma holds the first
}

// overPlane is a rectangle of a plane of the canvas: the premultiplied
// samples that go over it and how opaque they are.
type overPlane struct {
	x, y, w, h int
	stride     int
	p, a       []byte
}

// Place returns the cutout scaled to w×h canvas pixels with its top left
// corner at (x, y) of a canvasW×canvasH canvas. Neither the place nor the
// size need be whole pixels: where an edge of the picture falls inside a
// pixel, the pixel takes that much less of it. The picture may lie partly
// outside the canvas. It is resampled with the bicubic filter Scale uses.
//
// What is kept is the rectangle of the canvas where the picture is not
// wholly transparent, so a small mark in a large transparent picture costs
// what the mark covers. The result is nil when nothing shows.
func (c *Cutout) Place(canvasW, canvasH int, x, y, w, h float64) *Overlay {
	sw, sh := c.Size()
	if sw <= 0 || sh <= 0 || canvasW <= 0 || canvasH <= 0 || !(w > 0) || !(h > 0) ||
		math.IsInf(w, 0) || math.IsInf(h, 0) || math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return nil
	}
	o := &Overlay{canvasW: canvasW, canvasH: canvasH}
	// The chroma planes hold one sample for two luma samples each way, and
	// one more than half when the size is odd; they cover that much more of
	// the canvas (as in Placer.Place).
	scw, sch := c.col.ChromaSize()
	cwf := w * float64(2*scw) / float64(sw) / 2
	chf := h * float64(2*sch) / float64(sh) / 2
	var pl Placer
	pl.s = new(scaler)
	var edges []*placed
	// plane scales a plane of the cutout to the rectangle of a plane of the
	// canvas (dw×dh samples) that the picture touches there.
	plane := func(src []byte, sstride, sw, sh, dw, dh int, x, y, w, h float64) (dst []byte, x0, y0, rw, rh int) {
		x0, x1 := span(x, w, dw)
		y0, y1 := span(y, h, dh)
		rw, rh = x1-x0, y1-y0
		if rw <= 0 || rh <= 0 {
			return nil, 0, 0, 0, 0
		}
		dst = make([]byte, rw*rh)
		p := &placed{dst, rw, rw, rh, x - float64(x0), y - float64(y0), w, h, 0}
		pl.scale(p, src, sstride, sw, sh)
		edges = append(edges, p)
		return dst, x0, y0, rw, rh
	}
	col, al := c.col, c.alpha
	ccw, cch := (canvasW+1)/2, (canvasH+1)/2
	var l, ch overPlane
	l.p, l.x, l.y, l.w, l.h = plane(col.Y, col.YStride, sw, sh, canvasW, canvasH, x, y, w, h)
	l.a, _, _, _, _ = plane(al.Y, al.YStride, sw, sh, canvasW, canvasH, x, y, w, h)
	ch.p, ch.x, ch.y, ch.w, ch.h = plane(col.Cb, col.CStride, scw, sch, ccw, cch, x/2, y/2, cwf, chf)
	o.pcr, _, _, _, _ = plane(col.Cr, col.CStride, scw, sch, ccw, cch, x/2, y/2, cwf, chf)
	ch.a, _, _, _, _ = plane(al.Cb, al.CStride, scw, sch, ccw, cch, x/2, y/2, cwf, chf)
	l.stride, ch.stride = l.w, ch.w
	pl.s.run()
	for _, p := range edges {
		p.edges()
	}
	// The filter overshoots at an edge, and may leave a sample of colour
	// above its opacity, which is no colour at all.
	limit := func(p, a []byte) {
		for i, av := range a[:len(p)] {
			p[i] = min(p[i], av)
		}
	}
	limit(l.p, l.a)
	limit(ch.p, ch.a)
	limit(o.pcr, ch.a)

	o.luma, _ = l.trim(nil)
	o.chroma, o.pcr = ch.trim(o.pcr)
	if o.luma.w == 0 && o.chroma.w == 0 {
		return nil
	}
	return o
}

// trim returns the plane cut down to the rectangle outside which it is
// wholly transparent, and a second plane of samples (which may be nil) cut
// down with it.
func (p overPlane) trim(second []byte) (overPlane, []byte) {
	x0, y0, x1, y1 := p.w, p.h, 0, 0
	for j := range p.h {
		row := p.a[j*p.stride : j*p.stride+p.w]
		lo := 0
		for lo < len(row) && row[lo] == 0 {
			lo++
		}
		if lo == len(row) {
			continue
		}
		hi := len(row)
		for row[hi-1] == 0 {
			hi--
		}
		x0, x1 = min(x0, lo), max(x1, hi)
		y0, y1 = min(y0, j), j+1
	}
	if x1 <= x0 {
		return overPlane{}, nil
	}
	at := y0*p.stride + x0
	p.p, p.a = p.p[at:], p.a[at:]
	if second != nil {
		second = second[at:]
	}
	p.x, p.y, p.w, p.h = p.x+x0, p.y+y0, x1-x0, y1-y0
	return p, second
}

// Bounds returns the rectangle of the canvas, in pixels, outside which the
// overlay changes nothing.
func (o *Overlay) Bounds() image.Rectangle {
	if o == nil {
		return image.Rectangle{}
	}
	l, c := o.luma, o.chroma
	r := image.Rect(l.x, l.y, l.x+l.w, l.y+l.h)
	return r.Union(image.Rect(2*c.x, 2*c.y, min(2*(c.x+c.w), o.canvasW), min(2*(c.y+c.h), o.canvasH)))
}

// overWeight turns an opacity into the weight of kernels.Over.
func overWeight(opacity float64) int32 {
	if !(opacity > 0) { // also NaN
		return 0
	}
	if opacity >= 1 {
		return 1 << kernels.OverShift
	}
	return int32(math.Round(opacity * (1 << kernels.OverShift)))
}

// Over lays the overlay over f, in place: where the overlay is opaque f
// becomes the overlay's picture, where it is transparent f stays, and
// between the two are mixed, on the gamma-encoded samples as BlendInto mixes
// them. opacity makes the whole overlay more transparent: 1 shows it as it
// is, 0.5 at half strength, 0 not at all. It is taken in 256 steps.
//
// f must be a picture of the canvas the overlay was placed on, in BT.709
// limited range, as the pictures of an export are; one of another size is
// left alone. A nil overlay does nothing.
func (o *Overlay) Over(f *codec.VideoFrame, opacity float64) {
	w := overWeight(opacity)
	if o == nil || f == nil || w == 0 || f.Width != o.canvasW || f.Height != o.canvasH {
		return
	}
	o.luma.over(f.Y, f.YStride, o.luma.p, w)
	o.chroma.over(f.Cb, f.CStride, o.chroma.p, w)
	o.chroma.over(f.Cr, f.CStride, o.pcr, w)
}

// over lays the samples p of the plane's rectangle over a plane of a frame.
func (pl *overPlane) over(dst []byte, dstride int, p []byte, w int32) {
	if pl.w <= 0 || pl.h <= 0 {
		return
	}
	_ = dst[(pl.y+pl.h-1)*dstride+pl.x+pl.w-1]
	for j := range pl.h {
		d := (pl.y+j)*dstride + pl.x
		s := j * pl.stride
		kernels.Over(dst[d:d+pl.w], p[s:s+pl.w], pl.a[s:s+pl.w], w)
	}
}
