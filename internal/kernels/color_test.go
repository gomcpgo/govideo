package kernels

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
)

// colorFormats are the matrices and ranges a picture comes in: BT.709,
// BT.601 and BT.2020, each in limited and in full range.
var colorFormats = []struct {
	name   string
	kr, kb float64
	full   bool
}{
	{"709", 0.2126, 0.0722, false}, {"709 full", 0.2126, 0.0722, true},
	{"601", 0.299, 0.114, false}, {"601 full", 0.299, 0.114, true},
	{"2020", 0.2627, 0.0593, false}, {"2020 full", 0.2627, 0.0593, true},
}

// inParallel runs the tasks 0 to n-1 on as many goroutines as there are
// processors.
func inParallel(n int, task func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				task(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// TestConvertMatchesScalar holds ConvertLumaRow and ConvertChromaRow to the
// scalar code, byte for byte, for every triple of samples and every change
// from one of the formats to another.
func TestConvertMatchesScalar(t *testing.T) {
	t.Logf("vector kernels: %v", Vector())
	// A row of every luma sample against every Cr, at one Cb: the luma
	// counts up along the row, and Cr changes every 256 samples.
	const n = 1 << 16
	y, cr := make([]byte, n), make([]byte, n/2)
	for i := range y {
		y[i] = byte(i)
		cr[i/2] = byte(i >> 8)
	}
	// Every pair of chroma samples.
	u, v := make([]byte, n), make([]byte, n)
	for i := range u {
		u[i], v[i] = byte(i>>8), byte(i)
	}
	nf := len(colorFormats)
	inParallel(nf*nf*256, func(task int) {
		from, to, cbv := colorFormats[task/256/nf], colorFormats[task/256%nf], task%256
		c := NewYUVConv(from.kr, from.kb, from.full, to.kr, to.kb, to.full)
		cb := bytes.Repeat([]byte{byte(cbv)}, n/2)
		got, want := make([]byte, n), make([]byte, n)
		ConvertLumaRow(got, y, cb, cr, n, &c)
		convertLumaRowScalar(want, y, cb, cr, n, &c)
		if i := differ(got, want); i >= 0 {
			t.Errorf("%s to %s: luma of (%d, %d, %d) = %d, the scalar code gives %d", from.name, to.name, y[i], cbv, cr[i/2], got[i], want[i])
		}
		if cbv != 0 {
			return
		}
		got2, want2 := make([]byte, n), make([]byte, n)
		ConvertChromaRow(got, got2, u, v, n, &c)
		convertChromaRowScalar(want, want2, u, v, n, &c)
		if i := differ(got, want); i >= 0 {
			t.Errorf("%s to %s: Cb of (%d, %d) = %d, the scalar code gives %d", from.name, to.name, u[i], v[i], got[i], want[i])
		}
		if i := differ(got2, want2); i >= 0 {
			t.Errorf("%s to %s: Cr of (%d, %d) = %d, the scalar code gives %d", from.name, to.name, u[i], v[i], got2[i], want2[i])
		}
	})
}

// TestRGBMatchesScalar holds the kernels between R'G'B' and Y'CbCr to the
// scalar code for every colour, in each of the formats.
func TestRGBMatchesScalar(t *testing.T) {
	const n = 1 << 16
	// Every green and blue at one red, as one row and as a row of pairs of
	// equal pixels: a 2x2 block of one colour when it is given twice.
	y, cr := make([]byte, n), make([]byte, n/2)
	for i := range y {
		y[i] = byte(i)
		cr[i/2] = byte(i >> 8)
	}
	inParallel(len(colorFormats)*256, func(task int) {
		f, first := colorFormats[task/256], byte(task%256)
		toYUV := NewRGBToYUV(f.kr, f.kb, f.full)
		toRGB := NewYUVToRGB(f.kr, f.kb, f.full)

		rgba, pairs := make([]byte, 4*n), make([]byte, 8*n)
		for i := range n {
			px := [4]byte{first, byte(i >> 8), byte(i), byte(i * 7)}
			copy(rgba[4*i:], px[:])
			copy(pairs[8*i:], px[:])
			copy(pairs[8*i+4:], px[:])
		}
		got, want := make([]byte, n), make([]byte, n)
		RGBAToYRow(got, rgba, n, &toYUV)
		rgbaToYRowScalar(want, rgba, n, &toYUV)
		if i := differ(got, want); i >= 0 {
			t.Errorf("%s: luma of RGB %v = %d, the scalar code gives %d", f.name, rgba[4*i:4*i+3], got[i], want[i])
		}
		got2, want2 := make([]byte, n), make([]byte, n)
		RGBAToCbCrRow(got, got2, pairs, pairs, 2*n, &toYUV)
		rgbaToCbCrRowScalar(want, want2, pairs, pairs, 2*n, &toYUV)
		if i := differ(got, want); i >= 0 {
			t.Errorf("%s: Cb of RGB %v = %d, the scalar code gives %d", f.name, rgba[4*i:4*i+3], got[i], want[i])
		}
		if i := differ(got2, want2); i >= 0 {
			t.Errorf("%s: Cr of RGB %v = %d, the scalar code gives %d", f.name, rgba[4*i:4*i+3], got2[i], want2[i])
		}

		// Every luma and Cr at one Cb, to RGBA.
		cb := bytes.Repeat([]byte{first}, n/2)
		out, wantOut := make([]byte, 4*n), make([]byte, 4*n)
		YUVToRGBARow(out, y, cb, cr, n, &toRGB)
		yuvToRGBARowScalar(wantOut, y, cb, cr, n, &toRGB)
		if i := differ(out, wantOut); i >= 0 {
			t.Errorf("%s: RGBA of (%d, %d, %d) = %v, the scalar code gives %v", f.name, y[i/4], first, cr[i/8], out[i&^3:i|3+1], wantOut[i&^3:i|3+1])
		}
	})
}

// colorCase is a set of rows and of coefficients for the five colour
// kernels, made from a seed. kind 0 has the coefficients of a format; 1 has
// any that fit 16 bits, with offsets that fit 8, which the vector kernels
// take; 2 has any at all, which they must leave to the scalar code.
type colorCase struct {
	rgba0, rgba1, y, cb, cr []byte
	toYUV                   RGBToYUV
	toRGB                   YUVToRGB
	conv                    YUVConv
}

func newColorCase(seed uint64, n, kind int) *colorCase {
	r := rand.New(rand.NewPCG(seed, 17))
	fill := func(k int) []byte {
		s := make([]byte, k)
		switch r.IntN(4) {
		case 0:
			for i := range s {
				s[i] = [...]byte{0, 255}[r.IntN(2)]
			}
		default:
			for i := range s {
				s[i] = byte(r.Uint32())
			}
		}
		return s
	}
	c := &colorCase{rgba0: fill(4 * n), rgba1: fill(4 * n), y: fill(n), cb: fill(n), cr: fill(n)}
	a, b := colorFormats[r.IntN(len(colorFormats))], colorFormats[r.IntN(len(colorFormats))]
	c.toYUV = NewRGBToYUV(a.kr, a.kb, a.full)
	c.toRGB = NewYUVToRGB(a.kr, a.kb, a.full)
	c.conv = NewYUVConv(a.kr, a.kb, a.full, b.kr, b.kb, b.full)
	if kind == 0 {
		return c
	}
	coef := func() int32 {
		if kind == 2 && r.IntN(3) == 0 {
			return int32(r.Uint32())
		}
		if r.IntN(4) == 0 {
			return [...]int32{-32768, 32767, 0, 1, -1}[r.IntN(5)]
		}
		return int32(int16(r.Uint32()))
	}
	off := func() int32 {
		if kind == 2 && r.IntN(3) == 0 {
			return int32(r.Uint32())
		}
		return int32(r.IntN(256))
	}
	c.toYUV = RGBToYUV{off(), coef(), coef(), coef(), coef(), coef(), coef(), coef(), coef(), coef()}
	c.toRGB = YUVToRGB{off(), coef(), coef(), coef(), coef(), coef()}
	if kind == 1 && r.IntN(2) == 0 {
		// The blue of a real format has a coefficient past 16 bits.
		c.toRGB.BCb = int32(r.IntN(1 << 17))
	}
	c.conv = YUVConv{off(), off(), coef(), coef(), coef(), coef(), coef(), coef(), coef()}
	return c
}

// check runs the five kernels over the first n pixels of the case and
// compares each with the scalar code, with the bytes after what it writes.
func (c *colorCase) check(n int) error {
	const guard = 0x5a
	out := func(k int) []byte { return bytes.Repeat([]byte{guard}, k+9) }
	same := func(name string, got, want []byte) error {
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s of %d pixels: not what the scalar code gives (first at %d)", name, n, differ(got, want))
		}
		return nil
	}
	cn := (n + 1) / 2
	g0, w0 := out(n), out(n)
	RGBAToYRow(g0, c.rgba0, n, &c.toYUV)
	rgbaToYRowScalar(w0, c.rgba0, n, &c.toYUV)
	if err := same("RGBAToYRow", g0, w0); err != nil {
		return err
	}
	g0, w0 = out(cn), out(cn)
	g1, w1 := out(cn), out(cn)
	RGBAToCbCrRow(g0, g1, c.rgba0, c.rgba1, n, &c.toYUV)
	rgbaToCbCrRowScalar(w0, w1, c.rgba0, c.rgba1, n, &c.toYUV)
	if err := same("RGBAToCbCrRow", append(g0, g1...), append(w0, w1...)); err != nil {
		return err
	}
	g0, w0 = out(4*n), out(4*n)
	YUVToRGBARow(g0, c.y, c.cb, c.cr, n, &c.toRGB)
	yuvToRGBARowScalar(w0, c.y, c.cb, c.cr, n, &c.toRGB)
	if err := same("YUVToRGBARow", g0, w0); err != nil {
		return err
	}
	g0, w0 = out(n), out(n)
	ConvertLumaRow(g0, c.y, c.cb, c.cr, n, &c.conv)
	convertLumaRowScalar(w0, c.y, c.cb, c.cr, n, &c.conv)
	if err := same("ConvertLumaRow", g0, w0); err != nil {
		return err
	}
	g0, w0 = out(n), out(n)
	g1, w1 = out(n), out(n)
	ConvertChromaRow(g0, g1, c.cb, c.cr, n, &c.conv)
	convertChromaRowScalar(w0, w1, c.cb, c.cr, n, &c.conv)
	return same("ConvertChromaRow", append(g0, g1...), append(w0, w1...))
}

// TestColorRows runs the colour kernels over rows of every short length and
// some long ones, with the coefficients of the formats, with any that the
// vector kernels take and with any at all: all as the scalar code does
// them, and without a byte written past the end.
func TestColorRows(t *testing.T) {
	seed := uint64(0)
	for kind := range 3 {
		for n := 0; n <= 300; n++ {
			if n > 80 && n%37 != 0 {
				continue
			}
			for range 12 {
				seed++
				if err := newColorCase(seed, n, kind).check(n); err != nil {
					t.Fatalf("seed %d, kind %d: %v", seed, kind, err)
				}
			}
		}
	}
}

// FuzzColor holds the colour kernels to the scalar code for rows and
// coefficients made from any seed.
func FuzzColor(f *testing.F) {
	f.Add(uint64(1), uint16(33), uint8(0))
	f.Add(uint64(2), uint16(64), uint8(1))
	f.Add(uint64(3), uint16(17), uint8(2))
	f.Fuzz(func(t *testing.T, seed uint64, n uint16, kind uint8) {
		n %= 400
		if err := newColorCase(seed, int(n), int(kind%3)).check(int(n)); err != nil {
			t.Fatal(err)
		}
	})
}

// BenchmarkColorRow times the colour kernels over a row of 1920 pixels.
func BenchmarkColorRow(b *testing.B) {
	const n = 1920
	r := rand.New(rand.NewPCG(3, 4))
	fill := func(k int) []byte {
		s := make([]byte, k)
		for i := range s {
			s[i] = byte(r.Uint32())
		}
		return s
	}
	rgba0, rgba1 := fill(4*n), fill(4*n)
	y, cb, cr := fill(n), fill(n), fill(n)
	d0, d1, d4 := make([]byte, n), make([]byte, n), make([]byte, 4*n)
	toYUV := NewRGBToYUV(0.2126, 0.0722, false)
	toRGB := NewYUVToRGB(0.2126, 0.0722, false)
	conv := NewYUVConv(0.299, 0.114, true, 0.2126, 0.0722, false)
	b.Run("RGBAToY", func(b *testing.B) {
		for b.Loop() {
			RGBAToYRow(d0, rgba0, n, &toYUV)
		}
	})
	b.Run("RGBAToCbCr", func(b *testing.B) {
		for b.Loop() {
			RGBAToCbCrRow(d0, d1, rgba0, rgba1, n, &toYUV)
		}
	})
	b.Run("YUVToRGBA", func(b *testing.B) {
		for b.Loop() {
			YUVToRGBARow(d4, y, cb, cr, n, &toRGB)
		}
	})
	b.Run("ConvertLuma", func(b *testing.B) {
		for b.Loop() {
			ConvertLumaRow(d0, y, cb, cr, n, &conv)
		}
	})
	b.Run("ConvertChroma", func(b *testing.B) {
		for b.Loop() {
			ConvertChromaRow(d0, d1, cb, cr, n, &conv)
		}
	})
}
