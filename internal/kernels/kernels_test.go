package kernels

import "testing"

func TestRGBToYUVExactEndpoints(t *testing.T) {
	for _, full := range []bool{false, true} {
		c := NewRGBToYUV(0.2126, 0.0722, full)
		white := []byte{255, 255, 255, 255}
		black := []byte{0, 0, 0, 255}
		var y, cb, cr [1]byte
		RGBAToYRow(y[:], white, 1, &c)
		RGBAToCbCrRow(cb[:], cr[:], white, white, 1, &c)
		wantW, wantB := byte(235), byte(16)
		if full {
			wantW, wantB = 255, 0
		}
		if y[0] != wantW || cb[0] != 128 || cr[0] != 128 {
			t.Errorf("full=%v white → %d,%d,%d", full, y[0], cb[0], cr[0])
		}
		RGBAToYRow(y[:], black, 1, &c)
		if y[0] != wantB {
			t.Errorf("full=%v black → %d", full, y[0])
		}
	}
}

func TestYUVConvIdentity(t *testing.T) {
	c := NewYUVConv(0.2126, 0.0722, false, 0.2126, 0.0722, false)
	y := []byte{16, 100, 235, 17}
	cb := []byte{90, 200}
	cr := []byte{240, 30}
	dy, dcb, dcr := make([]byte, 4), make([]byte, 2), make([]byte, 2)
	ConvertLumaRow(dy, y, cb, cr, 4, &c)
	ConvertChromaRow(dcb, dcr, cb, cr, 2, &c)
	for i := range y {
		if dy[i] != y[i] {
			t.Errorf("luma %d → %d", y[i], dy[i])
		}
	}
	for i := range cb {
		if dcb[i] != cb[i] || dcr[i] != cr[i] {
			t.Errorf("chroma %d,%d → %d,%d", cb[i], cr[i], dcb[i], dcr[i])
		}
	}
}

func TestResampleKernels(t *testing.T) {
	const one = 1 << FilterShift
	src := []byte{10, 20, 30, 40}
	dst := make([]byte, 2)
	ResampleH(dst, src, []int32{0, 2}, []int16{one / 2, one / 2, one / 2, one / 2}, 2)
	if dst[0] != 15 || dst[1] != 35 {
		t.Errorf("ResampleH: %v", dst)
	}
	// Two rows of width 2, stride 3.
	plane := []byte{10, 20, 0, 30, 40, 0}
	ResampleV(dst, plane, 3, 2, 0, []int16{one / 4, one * 3 / 4}, make([]int32, 2))
	if dst[0] != 25 || dst[1] != 35 {
		t.Errorf("ResampleV: %v", dst)
	}
	// Overshoot clips instead of wrapping.
	ResampleH(dst[:1], []byte{255, 0}, []int32{0}, []int16{one + 2000, -2000}, 2)
	if dst[0] != 255 {
		t.Errorf("clip high: %d", dst[0])
	}
	ResampleH(dst[:1], []byte{0, 255}, []int32{0}, []int16{one + 2000, -2000}, 2)
	if dst[0] != 0 {
		t.Errorf("clip low: %d", dst[0])
	}
}

func TestAudioKernels(t *testing.T) {
	x, y := []float32{1, 2, 3}, []float32{10, 20, 30}
	w := []float32{1, 2, 3}
	if got := Dot(x, w); got != 14 {
		t.Errorf("dot = %g", got)
	}
	if l, r := Dot2(x, y, w); l != 14 || r != 140 {
		t.Errorf("dot of two rows = %g %g", l, r)
	}
	s := []float32{2, -4}
	Gain(s, 0.25)
	MixAdd(s, []float32{1, 1, 1})
	if s[0] != 1.5 || s[1] != 0 {
		t.Errorf("gain/mix: %v", s)
	}
}

func TestFieldMidRow(t *testing.T) {
	a := []byte{10, 0, 255, 0, 100}
	b := []byte{20, 0, 255, 255, 100}
	c := []byte{30, 0, 255, 255, 101}
	d := []byte{40, 255, 0, 0, 101}
	// (-a + 9b + 9c - d + 8) / 16: a ramp is continued, overshoot is
	// clipped, and halves round up.
	want := []byte{25, 0, 255, 255, 101}
	got := make([]byte, len(want))
	FieldMidRow(got, a, b, c, d)
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sample %d: %d, want %d", i, got[i], want[i])
		}
	}
}

func TestSplitPairs(t *testing.T) {
	// Every length around the 8-pair step, with guard bytes that must stay.
	for n := 0; n <= 40; n++ {
		src := make([]byte, 2*n+3)
		for i := range src {
			src[i] = byte(7*i + 1)
		}
		a, b := make([]byte, n+1), make([]byte, n+1)
		a[n], b[n] = 0xa5, 0x5a
		SplitPairs(a[:n], b[:n], src)
		for i := 0; i < n; i++ {
			if a[i] != src[2*i] || b[i] != src[2*i+1] {
				t.Fatalf("n=%d: pair %d is (%d, %d), want (%d, %d)", n, i, a[i], b[i], src[2*i], src[2*i+1])
			}
		}
		if a[n] != 0xa5 || b[n] != 0x5a {
			t.Fatalf("n=%d: wrote past the end", n)
		}
	}
}

func BenchmarkSplitPairs(b *testing.B) {
	const n = 960 // a chroma row of a 1920-wide picture
	src, u, v := make([]byte, 2*n), make([]byte, n), make([]byte, n)
	b.Run("words", func(b *testing.B) {
		b.SetBytes(2 * n)
		for i := 0; i < b.N; i++ {
			SplitPairs(u, v, src)
		}
	})
	b.Run("bytes", func(b *testing.B) {
		b.SetBytes(2 * n)
		for i := 0; i < b.N; i++ {
			for x := range u {
				u[x], v[x] = src[2*x], src[2*x+1]
			}
		}
	})
}

func TestBlend(t *testing.T) {
	const one = 1 << BlendShift
	a, b := make([]byte, 256*256), make([]byte, 256*256)
	for i := range a {
		a[i], b[i] = byte(i>>8), byte(i)
	}
	dst := make([]byte, len(a))
	for _, w := range []int32{0, 1, one / 3, one / 2, one - 1, one} {
		Blend(dst, a, b, w)
		for i, v := range dst {
			av, bv := int(a[i]), int(b[i])
			// Rounded to nearest, halves upwards.
			want := (av*(one-int(w)) + bv*int(w) + one/2) >> BlendShift
			if int(v) != want {
				t.Fatalf("weight %d: blend(%d, %d) = %d, want %d", w, av, bv, v, want)
			}
		}
		for c := 0; c < 256; c += 51 {
			BlendTo(dst[:256], b[:256], byte(c), w)
			for i, v := range dst[:256] {
				if want := (i*(one-int(w)) + c*int(w) + one/2) >> BlendShift; int(v) != want {
					t.Fatalf("weight %d: blend(%d, constant %d) = %d, want %d", w, i, c, v, want)
				}
			}
		}
	}
}
