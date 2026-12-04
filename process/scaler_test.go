package process

import (
	"bytes"
	"image/color"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/gomcpgo/govideo/codec"
)

// TestCrew: every piece is done once and once only, by a worker whose
// number is below the count asked for and that no other worker has at the
// same time.
func TestCrew(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(8))
	var c crew
	for _, n := range [][2]int{{0, 4}, {1, 1}, {1, 9}, {5, 0}, {7, 3}, {1000, 7}, {64, 64}, {3, 100}} {
		pieces, workers := n[0], n[1]
		done := make([]atomic.Int32, pieces)
		busy := make([]atomic.Int32, max(workers, 1))
		var bad atomic.Int32
		for round := 0; round < 3; round++ {
			c.run(pieces, workers, func(i, worker int) {
				if worker < 0 || worker >= min(workers, pieces) || busy[worker].Add(1) != 1 {
					bad.Add(1)
					return
				}
				done[i].Add(1)
				runtime.Gosched()
				busy[worker].Add(-1)
			})
		}
		want := int32(3)
		if workers <= 0 {
			want = 0
		}
		for i := range done {
			if got := done[i].Load(); got != want {
				t.Fatalf("%d pieces, %d workers: piece %d done %d times, want %d", pieces, workers, i, got, want)
			}
		}
		if bad.Load() != 0 {
			t.Fatalf("%d pieces, %d workers: %d pieces had a worker's number out of range or in use", pieces, workers, bad.Load())
		}
	}
}

// TestScalerProcessors: a picture scaled on several processors, its planes
// cut into bands, is byte for byte the picture one processor makes of whole
// planes. The cases reduce and enlarge, crop (Cover), leave bars (Contain),
// keep a width or a height, and place a picture at a fraction of a pixel
// and partly off the canvas.
func TestScalerProcessors(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	var bg color.Color = color.RGBA{40, 90, 200, 255}
	same := func(a, b *codec.VideoFrame) bool {
		return a.Width == b.Width && a.Height == b.Height && a.YStride == b.YStride && a.CStride == b.CStride &&
			bytes.Equal(a.Y, b.Y) && bytes.Equal(a.Cb, b.Cb) && bytes.Equal(a.Cr, b.Cr)
	}
	cut := 0 // cases whose planes were in more bands than there are planes
	var ft Fitter
	var pl Placer
	var into, placed *codec.VideoFrame
	for _, s := range [][2]int{{641, 359}, {1280, 720}, {300, 500}, {97, 801}} {
		src := randomFrame(s[0], s[1], int64(s[0]+3*s[1]))
		for _, c := range [][2]int{{320, 180}, {640, 360}, {801, 455}, {1280, 720}, {200, 600}, {1281, 97}, {641, 500}, {400, 359}} {
			for _, mode := range []FitMode{Contain, Cover, Stretch} {
				runtime.GOMAXPROCS(1)
				want := Fit(src, c[0], c[1], mode, bg)
				x, y := -0.37*float64(c[0]), 0.21*float64(c[1])
				w, h := 1.31*float64(c[0]), 0.83*float64(c[1])
				wantPlaced := new(Placer).Place(nil, src, c[0], c[1], x, y, w, h, bg)
				for _, procs := range []int{2, 5, 16} {
					runtime.GOMAXPROCS(procs)
					into = ft.Fit(into, src, c[0], c[1], mode, bg)
					if len(ft.s.bands) > 3 {
						cut++
					}
					if !same(into, want) {
						t.Fatalf("%dx%d on %dx%d, mode %d, %d processors: not the picture of one processor", s[0], s[1], c[0], c[1], mode, procs)
					}
					if mode != Contain {
						continue
					}
					placed = pl.Place(placed, src, c[0], c[1], x, y, w, h, bg)
					if len(pl.s.bands) > 3 {
						cut++
					}
					if !same(placed, wantPlaced) {
						t.Fatalf("%dx%d placed on %dx%d, %d processors: not the picture of one processor", s[0], s[1], c[0], c[1], procs)
					}
				}
			}
		}
		runtime.GOMAXPROCS(1)
		want := Scale(src, 499, 701)
		runtime.GOMAXPROCS(7)
		if got := Scale(src, 499, 701); !same(got, want) {
			t.Fatalf("%dx%d scaled on 7 processors: not the picture of one processor", s[0], s[1])
		}
	}
	if cut < 100 {
		t.Fatalf("only %d cases had their planes cut into bands", cut)
	}
}

// TestScalerAllocates: a picture large enough to go to several processors
// is fitted, and tone-mapped, without allocating, once the first has been.
// (testing.AllocsPerRun would not show it: it runs on one processor.)
//
// What is counted is every allocation of the process, and the Go runtime
// makes some of its own: the record of a goroutine is made anew when the
// processor that starts one has none to hand, and the runtime keeps up to
// 63 finished ones on a processor before another may have them. That is
// some 60 in the life of a process on two processors, however many pictures
// there are, so the pictures here are many and small: an allocation for
// each would be 500 at the least.
func TestScalerAllocates(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	src := randomFrame(512, 256, 3)
	var ft Fitter
	var into *codec.VideoFrame
	deep := (*codec.DeepFrame)(nil).Reuse(32, 64) // 32 chroma rows: two bands
	m, err := NewToneMapper(HDR{TransferHLG, 9})
	if err != nil {
		t.Fatal(err)
	}
	var mapped *codec.VideoFrame
	run := func() {
		into = ft.Fit(into, src, 256, 128, Contain, nil)
		mapped = m.Map(mapped, deep)
	}
	run()
	if len(ft.s.bands) <= 3 || m.bands <= 1 {
		t.Fatalf("the pictures were not cut into bands: %d and %d", len(ft.s.bands), m.bands)
	}
	// Which bands a worker takes is chance; what memory it has must not be.
	if len(ft.s.work) != 2 {
		t.Fatalf("%d workers' memory, want 2", len(ft.s.work))
	}
	for i, wk := range ft.s.work {
		if len(wk.mid) == 0 || len(wk.mid) != len(ft.s.work[0].mid) || len(wk.acc) != len(ft.s.work[0].acc) {
			t.Errorf("worker %d has %d bytes and %d sums, worker 0 %d and %d", i, len(wk.mid), len(wk.acc),
				len(ft.s.work[0].mid), len(ft.s.work[0].acc))
		}
	}
	const runs = 500
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		run()
	}
	runtime.ReadMemStats(&after)
	if n := after.Mallocs - before.Mallocs; n >= runs/2 {
		t.Errorf("%d allocations in %d pictures fitted and mapped", n, runs)
	} else {
		t.Logf("%d allocations in %d pictures fitted and mapped", n, runs)
	}
}

// TestScalerShortPlane: a plane too short for its size panics in the
// caller's goroutine, where it can be recovered from, and not in a worker's.
func TestScalerShortPlane(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	src := randomFrame(640, 360, 4)
	src.Y = src.Y[:len(src.Y)-1]
	defer func() {
		if recover() == nil {
			t.Error("no panic for a luma plane a byte short")
		}
	}()
	Scale(src, 320, 180)
}
