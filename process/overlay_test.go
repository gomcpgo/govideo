package process

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/gomcpgo/govideo/codec"
)

// cutoutPicture is a picture with every kind of transparency: a margin of
// nothing that hides a strong colour, opaque shapes with hard edges, and a
// ramp of translucency over a ramp of colour.
func cutoutPicture(w, h int) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.NRGBA{uint8(255 * x / w), uint8(255 * y / h), uint8(40 + 150*(x+y)/(w+h)), 255}
			switch {
			case x < w/8 || y < h/8 || x >= w-w/8 || y >= h-h/8:
				c = color.NRGBA{255, 0, 0, 0}
			case x < w/2 && y < h/2:
				// opaque
			case x >= w/2 && y < h/2:
				c.A = uint8(255 * (x - w/2) / (w / 2))
			case (x/7+y/5)%2 == 0:
				c = color.NRGBA{250, 250, 20, 128}
			default:
				c.A = uint8(255 * (y - h/2) / (h / 2))
			}
			m.SetNRGBA(x, y, c)
		}
	}
	return m
}

// plain is a frame of one colour.
func plain(w, h int, bg color.Color) *codec.VideoFrame {
	y, cb, cr := colorTo709(bg)
	return flat(w, h, y, cb, cr)
}

// worst returns the largest difference between two frames of one size, and
// where it is.
func worst(a, b *codec.VideoFrame) (d int, at string) {
	cmp := func(name string, p, q []byte, ps, qs, w, h int) {
		for y := range h {
			for x := range w {
				if e := int(p[y*ps+x]) - int(q[y*qs+x]); max(e, -e) > d {
					d, at = max(e, -e), fmt.Sprintf("%s (%d,%d): %d against %d", name, x, y, p[y*ps+x], q[y*qs+x])
				}
			}
		}
	}
	cw, ch := a.ChromaSize()
	cmp("Y", a.Y, b.Y, a.YStride, b.YStride, a.Width, a.Height)
	cmp("Cb", a.Cb, b.Cb, a.CStride, b.CStride, cw, ch)
	cmp("Cr", a.Cr, b.Cr, a.CStride, b.CStride, cw, ch)
	return d, at
}

// TestOverlayIsStillOverBackground lays a picture at its own size over a
// plain colour: that must be the picture FromImageOver makes of the image
// over that colour, which is how a still is shown. Every kind of image is
// tried.
func TestOverlayIsStillOverBackground(t *testing.T) {
	const w, h = 96, 64
	src := cutoutPicture(w, h)
	as := func(dst draw.Image) image.Image {
		draw.Draw(dst, dst.Bounds(), src, image.Point{}, draw.Src)
		return dst
	}
	pal := color.Palette{color.NRGBA{}, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 200, 30, 128}, color.NRGBA{20, 30, 250, 255}, color.NRGBA{255, 255, 255, 60}}
	images := map[string]image.Image{
		"NRGBA":    src,
		"RGBA":     as(image.NewRGBA(src.Rect)),
		"NRGBA64":  as(image.NewNRGBA64(src.Rect)),
		"Paletted": as(image.NewPaletted(src.Rect, pal)),
		"Gray":     as(image.NewGray(src.Rect)),
		"offset":   src.SubImage(image.Rect(8, 4, 88, 60)),
	}
	for name, img := range images {
		for _, bg := range []color.Color{color.Black, color.White, color.RGBA{30, 90, 200, 255}} {
			b := img.Bounds()
			got := plain(b.Dx(), b.Dy(), bg)
			ov := NewCutout(img, false).Place(b.Dx(), b.Dy(), 0, 0, float64(b.Dx()), float64(b.Dy()))
			ov.Over(got, 1)
			want := FromImageOver(img, bg)
			// Two roundings apart: the picture is multiplied by its opacity
			// when it is converted, and laid over afterwards.
			if d, at := worst(got, want); d > 2 {
				t.Errorf("%s over %v: off by %d at %s", name, bg, d, at)
			}
		}
	}
}

// TestOverlayScaled lays a picture over a plain colour at places and sizes
// that are not whole pixels. Scaling the picture with its transparency and
// laying it over the colour must give what Placer gives for the picture
// already laid over that colour: the two commute, which is the point of
// keeping the picture premultiplied.
func TestOverlayScaled(t *testing.T) {
	src := cutoutPicture(160, 120)
	// Smooth transparency only: where the filter overshoots at a hard edge,
	// the two ways clip differently.
	soft := image.NewNRGBA(src.Rect)
	for y := range 120 {
		for x := range 160 {
			a := 255 * math.Sin(math.Pi*float64(x)/160) * math.Sin(math.Pi*float64(y)/120)
			soft.SetNRGBA(x, y, color.NRGBA{uint8(40 + x), uint8(200 - y), uint8(90 + (x+y)/3), uint8(a)})
		}
	}
	solid := image.NewRGBA(src.Rect)
	for y := range 120 {
		for x := range 160 {
			solid.SetRGBA(x, y, color.RGBA{uint8(250 - x), uint8(40 + y), uint8(120 + x/2), 255})
		}
	}
	bg := color.RGBA{200, 60, 20, 255}
	const cw, ch = 128, 96
	for _, p := range [][4]float64{
		{0, 0, cw, ch}, {10, 6, 80, 60}, {10.5, 6.25, 81.3, 59.5}, {-20, -10, 200, 150}, {33, 17, 40, 30}, {60.2, 40.7, 300, 200}, {3, 5, 21, 13},
	} {
		// And an opaque picture, whose edges fall inside pixels: those take
		// that much less of it.
		for name, img := range map[string]image.Image{"soft": soft, "opaque": solid} {
			got := plain(cw, ch, bg)
			NewCutout(img, false).Place(cw, ch, p[0], p[1], p[2], p[3]).Over(got, 1)
			var pl Placer
			want := pl.Place(nil, FromImageOver(img, bg), cw, ch, p[0], p[1], p[2], p[3], bg)
			if d, at := worst(got, want); d > 3 {
				t.Errorf("%s at %v: off by %d at %s", name, p, d, at)
			}
		}
	}
}

// TestOverlayLimits scales a picture of hard edges, in colour and in
// transparency, where the filter overshoots: a sample of colour may come
// out above its opacity. Laid over white that would pass the top of a byte
// and come round as black; the bright picture must stay bright.
func TestOverlayLimits(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := 0; i < len(img.Pix); i += 4 {
		v := uint8(160 + rng.IntN(96))
		img.Pix[i], img.Pix[i+1], img.Pix[i+2] = v, v, v
		img.Pix[i+3] = uint8(255 * rng.IntN(2))
	}
	cut := NewCutout(img, false)
	for _, size := range [][2]float64{{40, 30}, {111, 77}, {263, 201}, {57.5, 31.25}, {23, 17}} {
		for _, op := range []float64{1, 0.6} {
			f := plain(280, 210, color.White)
			ov := cut.Place(280, 210, 3, 5, size[0], size[1])
			ov.Over(f, op)
			for i, v := range f.Y {
				if v < 120 {
					t.Fatalf("size %v, opacity %v: luma %d at (%d,%d) in a picture of nothing darker than 150", size, op, v, i%f.YStride, i/f.YStride)
				}
			}
			for i, a := range ov.luma.a[:ov.luma.stride*(ov.luma.h-1)+ov.luma.w] {
				if ov.luma.p[i] > a {
					t.Fatalf("size %v: a sample of %d with opacity %d", size, ov.luma.p[i], a)
				}
			}
		}
	}
}

// TestOverlayOpaque lays an opaque picture at its own size on whole pixels:
// inside it the frame must be the picture exactly (its chroma too where it
// starts on an even pixel), and outside it untouched.
func TestOverlayOpaque(t *testing.T) {
	const w, h = 40, 30
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 6), uint8(y * 8), uint8(x*y) | 1, 255})
		}
	}
	pic := FromImage(img)
	const cw, ch = 100, 80
	for _, at := range [][2]int{{0, 0}, {20, 10}, {21, 10}, {20, 11}, {60, 50}, {-10, -8}, {90, 70}} {
		f := plain(cw, ch, color.RGBA{10, 200, 90, 255})
		was := plain(cw, ch, color.RGBA{10, 200, 90, 255})
		ov := NewCutout(img, false).Place(cw, ch, float64(at[0]), float64(at[1]), w, h)
		ov.Over(f, 1)
		box := image.Rect(at[0], at[1], at[0]+w, at[1]+h).Intersect(image.Rect(0, 0, cw, ch))
		if got := ov.Bounds(); !box.In(got) || got.Dx() > box.Dx()+2 || got.Dy() > box.Dy()+2 {
			t.Errorf("at %v: bounds %v, want %v", at, got, box)
		}
		for y := range ch {
			for x := range cw {
				got, in := f.Y[y*f.YStride+x], image.Pt(x, y).In(box)
				if in && got != pic.Y[(y-at[1])*pic.YStride+x-at[0]] {
					t.Fatalf("at %v: luma (%d,%d) = %d, the picture has %d", at, x, y, got, pic.Y[(y-at[1])*pic.YStride+x-at[0]])
				}
				if !in && got != was.Y[y*was.YStride+x] {
					t.Fatalf("at %v: luma (%d,%d) outside the picture changed to %d", at, x, y, got)
				}
			}
		}
		if at[0]&1 != 0 || at[1]&1 != 0 {
			continue
		}
		for cy := range ch / 2 {
			for cx := range cw / 2 {
				in := image.Pt(2*cx, 2*cy).In(box)
				got, cr := f.Cb[cy*f.CStride+cx], f.Cr[cy*f.CStride+cx]
				if in {
					i := (cy-at[1]/2)*pic.CStride + cx - at[0]/2
					if got != pic.Cb[i] || cr != pic.Cr[i] {
						t.Fatalf("at %v: chroma (%d,%d) = %d,%d, the picture has %d,%d", at, cx, cy, got, cr, pic.Cb[i], pic.Cr[i])
					}
				} else if got != was.Cb[cy*was.CStride+cx] || cr != was.Cr[cy*was.CStride+cx] {
					t.Fatalf("at %v: chroma (%d,%d) outside the picture changed", at, cx, cy)
				}
			}
		}
	}
}

// TestOverlayOpacity lays a picture over at less than its own opacity.
func TestOverlayOpacity(t *testing.T) {
	const w, h = 32, 32
	white := Solid(w, h, color.White)
	ov := NewCutout(white, false).Place(w, h, 0, 0, w, h)
	for _, op := range []float64{0, 0.1, 0.25, 0.5, 0.9, 1, 2, math.NaN()} {
		f := plain(w, h, color.Black)
		ov.Over(f, op)
		k := op
		if !(k > 0) {
			k = 0
		}
		k = min(k, 1)
		if want := 16 + 219*k; math.Abs(float64(f.Y[5*w+7])-want) > 1.5 {
			t.Errorf("opacity %v: white over black is %d, want %.1f", op, f.Y[5*w+7], want)
		}
		if f.Cb[3*f.CStride+3] != 128 || f.Cr[3*f.CStride+3] != 128 {
			t.Errorf("opacity %v: grey over grey took on colour (%d, %d)", op, f.Cb[3*f.CStride+3], f.Cr[3*f.CStride+3])
		}
	}
	// A frame of another size is left alone, and so is everything by no overlay.
	f := plain(w+2, h, color.Black)
	ov.Over(f, 1)
	(*Overlay)(nil).Over(f, 1)
	if f.Y[0] != 16 {
		t.Error("a frame of another size was drawn on")
	}
}

// TestOverlayTrim checks that a small mark in a large transparent picture
// is kept as the mark alone.
func TestOverlayTrim(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 400, 300))
	mark := image.Rect(100, 50, 110, 56)
	draw.Draw(img, mark, image.NewUniform(color.NRGBA{255, 255, 255, 255}), image.Point{}, draw.Src)
	ov := NewCutout(img, false).Place(400, 300, 0, 0, 400, 300)
	if got := ov.Bounds(); got != mark {
		t.Errorf("bounds %v, want %v", got, mark)
	}
	if n := len(ov.luma.p[:ov.luma.stride*(ov.luma.h-1)+ov.luma.w]); n > 400*6 {
		t.Errorf("the mark's rows hold %d samples", n)
	}
	if NewCutout(image.NewNRGBA(image.Rect(0, 0, 40, 30)), false).Place(400, 300, 0, 0, 40, 30) != nil {
		t.Error("a picture of nothing made an overlay")
	}
}

// TestOverlayAnywhere places a picture at all sorts of places and sizes,
// on and off the canvas: nothing may be written outside the bounds given.
func TestOverlayAnywhere(t *testing.T) {
	src := NewCutout(cutoutPicture(64, 48), false)
	rng := rand.New(rand.NewPCG(1, 2))
	const cw, ch = 71, 53 // odd, so the last chroma sample is half off the picture
	for i := range 400 {
		x, y := rng.Float64()*200-100, rng.Float64()*160-80
		w, h := math.Exp(rng.Float64()*8-2), math.Exp(rng.Float64()*8-2)
		if i%7 == 0 {
			x, y, w, h = math.Round(x), math.Round(y), math.Round(w)+1, math.Round(h)+1
		}
		ov := src.Place(cw, ch, x, y, w, h)
		f, was := plain(cw, ch, color.RGBA{90, 20, 160, 255}), plain(cw, ch, color.RGBA{90, 20, 160, 255})
		ov.Over(f, 0.7)
		b := ov.Bounds()
		if off := x >= cw || y >= ch || x+w <= 0 || y+h <= 0; off && ov != nil {
			t.Errorf("a picture at (%v,%v) of %vx%v, off the canvas, made an overlay", x, y, w, h)
		}
		if !b.In(image.Rect(0, 0, cw, ch)) {
			t.Fatalf("bounds %v outside the canvas", b)
		}
		for py := range ch {
			for px := range cw {
				if !image.Pt(px, py).In(b) && f.Y[py*f.YStride+px] != was.Y[py*was.YStride+px] {
					t.Fatalf("(%v,%v) %vx%v: luma (%d,%d) changed outside the bounds %v", x, y, w, h, px, py, b)
				}
				if !image.Pt(px&^1, py&^1).In(b) && f.Cb[py/2*f.CStride+px/2] != was.Cb[py/2*was.CStride+px/2] {
					t.Fatalf("(%v,%v) %vx%v: chroma (%d,%d) changed outside the bounds %v", x, y, w, h, px/2, py/2, b)
				}
			}
		}
	}
	for _, bad := range [][4]float64{{0, 0, 0, 10}, {0, 0, 10, -1}, {math.NaN(), 0, 10, 10}, {0, math.Inf(1), 10, 10}, {0, 0, math.Inf(1), 10}, {0, 0, math.NaN(), 10}} {
		if src.Place(cw, ch, bad[0], bad[1], bad[2], bad[3]) != nil {
			t.Errorf("Place(%v) made an overlay", bad)
		}
	}
	if src.Place(0, 10, 0, 0, 5, 5) != nil {
		t.Error("an overlay on a canvas of no width")
	}
}

// TestCutoutOriented checks that an image Orient has turned is taken
// turned, transparency and all.
func TestCutoutOriented(t *testing.T) {
	src := cutoutPicture(48, 32)
	for o := 1; o <= 8; o++ {
		view := Orient(src, o)
		b := view.Bounds()
		turned := image.NewNRGBA(b)
		draw.Draw(turned, b, view, b.Min, draw.Src)
		bg := color.RGBA{20, 120, 220, 255}
		got, want := plain(b.Dx(), b.Dy(), bg), plain(b.Dx(), b.Dy(), bg)
		NewCutout(view, false).Place(b.Dx(), b.Dy(), 0, 0, float64(b.Dx()), float64(b.Dy())).Over(got, 1)
		NewCutout(turned, false).Place(b.Dx(), b.Dy(), 0, 0, float64(b.Dx()), float64(b.Dy())).Over(want, 1)
		if w, h := NewCutout(view, false).Size(); w != b.Dx() || h != b.Dy() {
			t.Errorf("orientation %d: size %dx%d, want %dx%d", o, w, h, b.Dx(), b.Dy())
		}
		if d, at := worst(got, want); d > 1 {
			t.Errorf("orientation %d: off by %d at %s", o, d, at)
		}
	}
}

// TestCutoutVideoRange checks Y'CbCr images: of the full range as JPEG
// stores them, and of limited range with transparency as lossy WebP does,
// against the conversions stills go through.
func TestCutoutVideoRange(t *testing.T) {
	const w, h = 48, 32
	m := image.NewNYCbCrA(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for y := range h {
		for x := range w {
			m.Y[m.YOffset(x, y)] = uint8(16 + 219*x/w)
			m.A[m.AOffset(x, y)] = uint8(255 * y / (h - 1))
			m.Cb[m.COffset(x, y)], m.Cr[m.COffset(x, y)] = uint8(60+x), uint8(200-2*y)
		}
	}
	bg := color.RGBA{200, 200, 40, 255}
	place := func(c *Cutout) *codec.VideoFrame {
		f := plain(w, h, bg)
		c.Place(w, h, 0, 0, w, h).Over(f, 1)
		return f
	}
	if d, at := worst(place(NewCutout(m, true)), FromVideoNYCbCrA(m, bg)); d > 2 {
		t.Errorf("limited range with transparency: off by %d at %s", d, at)
	}
	if d, at := worst(place(NewCutout(m, false)), FromImageOver(m, bg)); d > 2 {
		t.Errorf("full range with transparency: off by %d at %s", d, at)
	}
	if d, at := worst(place(NewCutout(&m.YCbCr, false)), FromImage(&m.YCbCr)); d != 0 {
		t.Errorf("full range, opaque: off by %d at %s", d, at)
	}
	if d, at := worst(place(NewCutout(&m.YCbCr, true)), FromVideoYCbCr(&m.YCbCr)); d != 0 {
		t.Errorf("limited range, opaque: off by %d at %s", d, at)
	}
}

func BenchmarkOver(b *testing.B) {
	const cw, ch = 1920, 1080
	f := plain(cw, ch, color.RGBA{40, 90, 160, 255})
	for _, c := range []struct {
		name string
		w, h int
	}{{"logo 320x120", 320, 120}, {"caption 1200x140", 1200, 140}, {"whole 1920x1080", cw, ch}} {
		ov := NewCutout(cutoutPicture(c.w, c.h), false).Place(cw, ch, 100, 80, float64(c.w), float64(c.h))
		if c.w == cw {
			ov = NewCutout(cutoutPicture(c.w, c.h), false).Place(cw, ch, 0, 0, cw, ch)
		}
		for _, op := range []float64{1, 0.5} {
			b.Run(fmt.Sprintf("%s/opacity %v", c.name, op), func(b *testing.B) {
				for b.Loop() {
					ov.Over(f, op)
				}
			})
		}
	}
}
