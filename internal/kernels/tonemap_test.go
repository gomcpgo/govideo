package kernels

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"testing"
)

// testToneMap returns a tone map like those the process package builds, for
// an HLG or a PQ source in BT.2020: near enough to them that a benchmark
// reads the tables as a picture does. (The process package's tests hold the
// real ones to the formulas.)
func testToneMap(hlg bool) *ToneMap {
	t := &ToneMap{HLG: hlg}
	t.YOff, t.YMul = 4096, 1.0/56064
	const kr, kb, cs = 0.2627, 0.0593, 57344.0
	t.RCr, t.BCb = 2*(1-kr)/cs, 2*(1-kb)/cs
	t.GCb, t.GCr = -kb*2*(1-kb)/(1-kr-kb)/cs, -kr*2*(1-kr)/(1-kr-kb)/cs
	t.Linear.Set(func(e float64) float64 {
		if !hlg {
			p := math.Pow(e, 1/78.84375)
			return 10 * math.Pow(math.Max(p-0.8359375, 0)/(18.8515625-18.6875*p), 1/0.1593017578125)
		}
		if e <= 0.5 {
			return e * e / 3
		}
		return (math.Exp((e-0.55991073)/0.17883277) + 0.28466892) / 12
	})
	t.OOTF.Set(func(y float64) float64 { return math.Pow(y, 0.2) })
	t.Gain.Set(func(m float64) float64 {
		if m == 0 {
			return math.Pow(3, 1.2)
		}
		scene := math.Pow(m, 1/1.2)
		signal := math.Sqrt(3 * scene)
		if scene > 1.0/12 {
			signal = 0.17883277*math.Log(12*scene-0.28466892) + 0.55991073
		}
		return math.Pow(signal, 2.4) / m
	})
	t.Gamma.Set(func(x float64) float64 { return math.Pow(x, 1/2.4) })
	t.M = [9]float32{1.660491, -0.587641, -0.072850, -0.124550, 1.132900, -0.008349, -0.018151, -0.100579, 1.118730}
	t.WR, t.WG, t.WB = 0.2126, 0.7152, 0.0722
	t.YR, t.YG, t.YB = 219*0.2126, 219*0.7152, 219*0.0722
	t.PbMul, t.PrMul = 224/1.8556, 224/1.5748
	return t
}

// toneRows returns n pixels of each of four kinds of 10-bit row, as a deep
// frame holds them: a picture (slow changes with some noise, colours near
// grey), every sample anywhere in the range a decoder can give, saturated
// colours, and bright ones.
func toneRows(rng *rand.Rand, n int) (y, cb, cr [][]uint16) {
	for kind := range 4 {
		ys, us, vs := make([]uint16, n), make([]uint16, (n+1)/2), make([]uint16, (n+1)/2)
		for i := range ys {
			switch kind {
			case 0:
				ys[i] = uint16(300+200*math.Sin(float64(i)/90)+float64(rng.IntN(17))) << 6
			case 1:
				ys[i] = uint16(rng.IntN(1024)) << 6
			case 2:
				ys[i] = uint16(200+rng.IntN(400)) << 6
			default:
				ys[i] = uint16(700+rng.IntN(324)) << 6
			}
		}
		for i := range us {
			switch kind {
			case 0:
				us[i] = uint16(512+40*math.Sin(float64(i)/70)+float64(rng.IntN(5))) << 6
				vs[i] = uint16(512+30*math.Cos(float64(i)/50)+float64(rng.IntN(5))) << 6
			case 3:
				us[i], vs[i] = uint16(480+rng.IntN(64))<<6, uint16(480+rng.IntN(64))<<6
			default:
				us[i], vs[i] = uint16(rng.IntN(1024))<<6, uint16(rng.IntN(1024))<<6
			}
		}
		y, cb, cr = append(y, ys), append(cb, us), append(cr, vs)
	}
	return y, cb, cr
}

// toneRowScalar is ToneMapRow by the scalar steps, a pixel at a time: the
// meaning of the kernel, with nothing of its blocks.
func toneRowScalar(dstY []byte, pb, pr []float32, y, cb, cr []uint16, n int, t *ToneMap) {
	var r, g, b [1]float32
	for i := range n {
		// A pixel of an odd place reads the chroma of the pair it is in.
		c := i >> 1
		toneLightScalar(r[:], g[:], b[:], y[i:], cb[c:], cr[c:], t)
		toneDisplayScalar(r[:], g[:], b[:], t)
		toneGainScalar(r[:], g[:], b[:], t)
		toneEncodeScalar(dstY[i:i+1], pb[i:], pr[i:], r[:], g[:], b[:], t)
	}
}

// equal32 reports whether two rows of numbers are the same numbers. (A zero
// may have either sign: nothing made from it differs.)
func equal32(a, b []float32) int {
	for i := range a {
		if a[i] != b[i] && !(a[i] != a[i] && b[i] != b[i]) {
			return i
		}
	}
	return -1
}

// checkToneRow holds ToneMapRow and ToneMapChromaRow of this build to the
// scalar code for one row of n pixels: every byte of luma, every colour
// difference and every chroma sample, and nothing written past the row.
func checkToneRow(t *testing.T, y, cb, cr []uint16, n int, tm *ToneMap) {
	t.Helper()
	const guard = 0xa5
	got, want := make([]byte, n+8), make([]byte, n+8)
	for i := range got {
		got[i], want[i] = guard, guard
	}
	pb, pr := make([]float32, n), make([]float32, n)
	wpb, wpr := make([]float32, n), make([]float32, n)
	ToneMapRow(got, pb, pr, y, cb, cr, n, tm)
	toneRowScalar(want, wpb, wpr, y, cb, cr, n, tm)
	if string(got) != string(want) {
		t.Fatalf("%d pixels: luma differs from the scalar code's", n)
	}
	if i := equal32(pb, wpb); i >= 0 {
		t.Fatalf("%d pixels: pb[%d] is %g, the scalar code's %g", n, i, pb[i], wpb[i])
	}
	if i := equal32(pr, wpr); i >= 0 {
		t.Fatalf("%d pixels: pr[%d] is %g, the scalar code's %g", n, i, pr[i], wpr[i])
	}

	// The chroma of this row and of the same differences in another order.
	pb1, pr1 := make([]float32, n), make([]float32, n)
	for i := range pb1 {
		pb1[i], pr1[i] = pr[n-1-i], pb[n-1-i]
	}
	cn := (n + 1) / 2
	gb, gr, wb, wr := make([]byte, cn+8), make([]byte, cn+8), make([]byte, cn+8), make([]byte, cn+8)
	for i := range gb {
		gb[i], gr[i], wb[i], wr[i] = guard, guard, guard, guard
	}
	ToneMapChromaRow(gb, gr, pb, pr, pb1, pr1, n)
	toneMapChromaRowScalar(wb, wr, pb, pr, pb1, pr1, n)
	if string(gb) != string(wb) || string(gr) != string(wr) {
		t.Fatalf("%d pixels: chroma differs from the scalar code's", n)
	}
}

// TestToneMapMatchesScalar holds the kernels of this build to the scalar
// code, which is their meaning, for rows of every length up to 70 and some
// longer than a block, of each kind of content, for both kinds of source.
func TestToneMapMatchesScalar(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 9))
	for _, hlg := range []bool{true, false} {
		tm := testToneMap(hlg)
		for _, n := range append(rand.Perm(71), toneBlock-1, toneBlock, toneBlock+1, 2*toneBlock+3, 1501) {
			ys, cbs, crs := toneRows(rng, n)
			for kind := range ys {
				checkToneRow(t, ys[kind], cbs[kind], crs[kind], n, tm)
			}
		}
	}
}

// TestToneMapEverySample takes every 10-bit luma sample, and every chroma
// sample with it, through the kernels of this build and the scalar code.
func TestToneMapEverySample(t *testing.T) {
	const n = 1024
	y, cb, cr := make([]uint16, n), make([]uint16, n/2), make([]uint16, n/2)
	for i := range y {
		y[i] = uint16(i) << 6
	}
	for _, hlg := range []bool{true, false} {
		tm := testToneMap(hlg)
		for c := 0; c < 1024; c += 3 {
			for i := range cb {
				cb[i], cr[i] = uint16(c)<<6, uint16((c*7+2*i)%1024)<<6
			}
			checkToneRow(t, y, cb, cr, n, tm)
			checkToneRow(t, y, cr, cb, n, tm)
		}
	}
}

// TestToneMapChromaSum pins the order in which a chroma sample's four
// colour differences are added: the two of each row, then the two sums.
// Real differences are small and nearly any order gives the same byte, so
// these are numbers that lose a one when they are added in another order.
func TestToneMapChromaSum(t *testing.T) {
	const big = 1 << 24
	for n := 2; n <= 41; n++ {
		pb0, pr0, pb1, pr1 := make([]float32, n), make([]float32, n), make([]float32, n), make([]float32, n)
		for i := range n {
			pb1[i], pr0[i], pr1[i] = 1, 1, 1
			pb0[i] = big
			if i%2 == 1 {
				pb0[i], pr0[i], pr1[i] = -big, big, -big
			}
		}
		cn := (n + 1) / 2
		cb, cr, wb, wr := make([]byte, cn), make([]byte, cn), make([]byte, cn), make([]byte, cn)
		ToneMapChromaRow(cb, cr, pb0, pr0, pb1, pr1, n)
		toneMapChromaRowScalar(wb, wr, pb0, pr0, pb1, pr1, n)
		if string(cb) != string(wb) || string(cr) != string(wr) {
			t.Fatalf("%d pixels: chroma differs from the scalar code's", n)
		}
		// (big - big) + (1 + 1) is 2; (1 + big) + (1 - big) is 1, the
		// first sum having no room for its one.
		for i := range n / 2 {
			if cb[i] != 129 || cr[i] != 128 {
				t.Fatalf("%d pixels: chroma sample %d is %d, %d, want 129, 128", n, i, cb[i], cr[i])
			}
		}
	}
}

// TestToneTables reads tables of known functions between their entries. A
// ToneCurve is within about a part in 10,000 of a curve of light from 2^-24
// up, and exact at 0 and 1. Below 2^-24 its pieces are even steps from zero,
// and a curve that is steepest there is out by more of its value, which is
// then next to nothing: the encoding gamma by a fiftieth of an output step,
// and HLG's factor on light that is a hundred-millionth of the peak. And
// reading outside 0..1, or at something that is not a number, stays inside
// the table.
func TestToneTables(t *testing.T) {
	var c ToneCurve
	for _, curve := range []struct{ power, dark float64 }{{1 / 2.4, 1e-4}, {0.2, 0.01}, {1, 1e-9}} {
		c.Set(func(x float64) float64 { return math.Pow(x, curve.power) })
		if got := c.at(0); got != 0 {
			t.Errorf("power %.3f: at 0 the curve is %g", curve.power, got)
		}
		if got := c.at(1); math.Abs(float64(got)-1) > 1e-7 {
			t.Errorf("power %.3f: at 1 the curve is %g", curve.power, got)
		}
		for x := 1e-12; x < 1; x *= 1.0007 {
			got, want := float64(c.at(float32(x))), math.Pow(float64(float32(x)), curve.power)
			limit := 1.5e-4 * want
			if x < toneFloor {
				limit = curve.dark
			}
			if math.Abs(got-want) > limit {
				t.Fatalf("power %.3f: at %g the curve is %g, want %g", curve.power, x, got, want)
			}
		}
	}
	var l ToneLinear
	l.Set(func(x float64) float64 { return 3*x*x + 1 })
	for i := 0; i <= ToneLinearSize; i++ {
		x := float64(i) / ToneLinearSize
		if got, want := float64(l.at(float32(x))), 3*x*x+1; math.Abs(got-want) > 5e-7 {
			t.Fatalf("the table at entry %d is %g, want %g", i, got, want)
		}
	}
	if got, want := float64(l.at(0.30001)), 3*0.30001*0.30001+1; math.Abs(got-want) > 1e-6 {
		t.Errorf("the table between entries is %g, want %g", got, want)
	}
	if l.at(-3) != 1 || l.at(float32(math.Inf(-1))) != 1 || l.at(float32(math.NaN())) != 1 {
		t.Error("the table is not its first value below zero")
	}
	if got := l.at(7); math.Abs(float64(got)-4) > 5e-7 {
		t.Errorf("the table above 1 is %g, want its last value, 4", got)
	}
	for _, x := range []float32{-1, 2, 1e30, float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN())} {
		c.at(x) // the place is not one the kernel reads at; it must not panic
	}
}

// TestToneMapBadNumbers gives the kernels coefficients and tables no tone
// map has: infinite, not numbers, huge. What comes out means nothing, but
// every table read stays in its table and nothing is written past the row.
func TestToneMapBadNumbers(t *testing.T) {
	rng := rand.New(rand.NewPCG(8, 1))
	const n = 300
	ys, cbs, crs := toneRows(rng, n)
	bad := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 3e38, -3e38, 1e-40}
	for round := range 400 {
		tm := testToneMap(round%2 == 0)
		for _, p := range []*float32{&tm.YOff, &tm.YMul, &tm.RCr, &tm.GCb, &tm.GCr, &tm.BCb, &tm.M[rng.IntN(9)], &tm.WR, &tm.WG, &tm.WB, &tm.YR, &tm.YG, &tm.YB, &tm.PbMul, &tm.PrMul} {
			if rng.IntN(4) == 0 {
				*p = bad[rng.IntN(len(bad))]
			}
		}
		for _, table := range [][]float32{tm.Linear[:], tm.OOTF[:], tm.Gain[:], tm.Gamma[:]} {
			if rng.IntN(3) == 0 {
				for i := range table {
					if rng.IntN(5) == 0 {
						table[i] = math.Float32frombits(rng.Uint32())
					}
				}
			}
		}
		const guard = 0x5a
		dst, cb, cr := make([]byte, n+8), make([]byte, n/2+8), make([]byte, n/2+8)
		for i := range dst {
			dst[i] = guard
		}
		for i := range cb {
			cb[i], cr[i] = guard, guard
		}
		pb, pr := make([]float32, n), make([]float32, n)
		kind := round % len(ys)
		ToneMapRow(dst, pb, pr, ys[kind], cbs[kind], crs[kind], n, tm)
		ToneMapChromaRow(cb, cr, pb, pr, pr, pb, n)
		for i := range 8 {
			if dst[n+i] != guard || cb[n/2+i] != guard || cr[n/2+i] != guard {
				t.Fatalf("round %d: written past the row", round)
			}
		}
	}
}

// FuzzToneMap holds the kernels of this build to the scalar code for any
// samples, with the coefficients and tables of each kind of source and with
// tables of no shape at all.
func FuzzToneMap(f *testing.F) {
	seed := make([]byte, 4+6*150)
	for i := range seed {
		seed[i] = byte(i * 59)
	}
	f.Add(seed)
	f.Add(make([]byte, 4+6*9))
	f.Add([]byte{3, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0})
	maps := [2]*ToneMap{testToneMap(true), testToneMap(false)}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 {
			return
		}
		tm := *maps[data[0]&1]
		if data[0]&2 != 0 {
			// Full range, and the matrix of other primaries.
			tm.YOff, tm.YMul = 0, 1.0/65472
			tm.RCr, tm.GCb, tm.GCr, tm.BCb = tm.RCr*0.875, tm.GCb*0.875, tm.GCr*0.875, tm.BCb*0.875
			tm.M = [9]float32{1.224940, -0.224940, 0, -0.042057, 1.042057, 0, -0.019638, -0.078636, 1.098274}
		}
		if data[0]&4 != 0 {
			// Tables of anything: numbers between -2 and 6 in no order.
			rng := rand.New(rand.NewPCG(uint64(binary.LittleEndian.Uint32(data)), 7))
			for _, table := range [][]float32{tm.Linear[:], tm.OOTF[:], tm.Gain[:], tm.Gamma[:]} {
				for i := range table {
					table[i] = rng.Float32()*8 - 2
				}
			}
		}
		data = data[4:]
		n := min(len(data)/6, 700)
		y, cb, cr := make([]uint16, n), make([]uint16, (n+1)/2), make([]uint16, (n+1)/2)
		for i := range y {
			y[i] = binary.LittleEndian.Uint16(data[6*i:])
			cb[i/2], cr[i/2] = binary.LittleEndian.Uint16(data[6*i+2:]), binary.LittleEndian.Uint16(data[6*i+4:])
		}
		checkToneRow(t, y, cb, cr, n, &tm)
	})
}

// BenchmarkToneMapRow is the cost of a row of 1920 pixels and of its share
// of a chroma row: of a picture, and of samples drawn from the whole range,
// which no picture is like.
func BenchmarkToneMapRow(b *testing.B) {
	const n = 1920
	ys, cbs, crs := toneRows(rand.New(rand.NewPCG(1, 1)), n)
	dst, pb, pr := make([]byte, n), make([]float32, n), make([]float32, n)
	for _, c := range []struct {
		name string
		hlg  bool
		kind int
	}{{"HLG", true, 0}, {"PQ", false, 0}, {"HLG/noise", true, 1}, {"PQ/noise", false, 1}} {
		tm := testToneMap(c.hlg)
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				ToneMapRow(dst, pb, pr, ys[c.kind], cbs[c.kind], crs[c.kind], n, tm)
			}
		})
	}
	b.Run("chroma", func(b *testing.B) {
		cb, cr := make([]byte, n/2), make([]byte, n/2)
		for b.Loop() {
			ToneMapChromaRow(cb, cr, pb, pr, pb, pr, n)
		}
	})
}
