package process

import (
	"bytes"
	"fmt"
	"math/rand"
	"runtime"
	"testing"

	"github.com/gomcpgo/govideo/codec"
)

// turnedPlane is a w×h plane turned clockwise by d, by the definition and a
// sample at a time: what the faster code is held to. The result has no
// padding.
func turnedPlane(src []byte, stride, w, h, d int) []byte {
	dw, dh := w, h
	if d != 180 {
		dw, dh = h, w
	}
	out := make([]byte, dw*dh)
	for y := range dh {
		for x := range dw {
			var sx, sy int
			switch d {
			case 90:
				sx, sy = y, h-1-x
			case 180:
				sx, sy = w-1-x, h-1-y
			case 270:
				sx, sy = w-1-y, x
			}
			out[y*dw+x] = src[sy*stride+sx]
		}
	}
	return out
}

// paddedFrame is a frame of random samples whose rows are further apart
// than they are long, with the padding filled with other random samples: a
// turn that read a row by its stride's length would show them.
func paddedFrame(w, h, ypad, cpad int, seed int64) *codec.VideoFrame {
	cw, ch := (w+1)/2, (h+1)/2
	f := &codec.VideoFrame{Width: w, Height: h, YStride: w + ypad, CStride: cw + cpad, Matrix: 1}
	// The last row has no padding after it, as a plane cut out of a larger
	// buffer may not.
	f.Y = make([]byte, f.YStride*(h-1)+w)
	f.Cb = make([]byte, f.CStride*(ch-1)+cw)
	f.Cr = make([]byte, f.CStride*(ch-1)+cw)
	r := rand.New(rand.NewSource(seed))
	r.Read(f.Y)
	r.Read(f.Cb)
	r.Read(f.Cr)
	return f
}

// TestRotateEverySize holds the turning of a picture to the definition of a
// turn, sample for sample: for sizes on both sides of the eight samples the
// code moves at a time and of the 64 rows it writes together, for rows with
// padding between them, and on one processor and several, where a picture
// large enough is cut into pieces that different processors turn.
func TestRotateEverySize(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	sizes := [][2]int{{640, 362}, {363, 641}, {1281, 723}, {130, 2}, {2, 130}}
	for _, n := range []int{1, 2, 3, 7, 8, 9, 15, 16, 17, 31, 33, 63, 64, 65, 127, 129} {
		for _, m := range []int{1, 2, 7, 8, 9, 16, 17, 64, 67, 130} {
			sizes = append(sizes, [2]int{n, m})
		}
	}
	var into *codec.VideoFrame
	for i, s := range sizes {
		w, h := s[0], s[1]
		src := randomFrame(w, h, int64(i))
		if i%3 != 0 {
			src = paddedFrame(w, h, 1+i%13, i%5, int64(i))
		}
		src.Matrix, src.FullRange = 6, true
		cw, ch := src.ChromaSize()
		for _, d := range []int{90, 180, 270} {
			wantY := turnedPlane(src.Y, src.YStride, w, h, d)
			wantCb := turnedPlane(src.Cb, src.CStride, cw, ch, d)
			wantCr := turnedPlane(src.Cr, src.CStride, cw, ch, d)
			dw, dh := w, h
			if d != 180 {
				dw, dh = h, w
			}
			for _, procs := range []int{1, 2, 5, 16} {
				if procs > 1 && w*h < minTurn {
					continue // one processor turns it whatever there are
				}
				runtime.GOMAXPROCS(procs)
				// A frame larger than is needed, and what is in it from the
				// picture before, must not show.
				into = RotateInto(into, src, d)
				if into.Width != dw || into.Height != dh || into.YStride != dw || into.CStride != (dw+1)/2 ||
					into.Matrix != 6 || !into.FullRange {
					t.Fatalf("%dx%d by %d: a frame of %dx%d, strides %d and %d, matrix %d", w, h, d,
						into.Width, into.Height, into.YStride, into.CStride, into.Matrix)
				}
				if !bytes.Equal(into.Y, wantY) || !bytes.Equal(into.Cb, wantCb) || !bytes.Equal(into.Cr, wantCr) {
					t.Fatalf("%dx%d (strides %d, %d) by %d on %d processors: not the picture turned", w, h,
						src.YStride, src.CStride, d, procs)
				}
			}
		}
	}
}

// TestRotatePieces: a picture is cut into pieces that the processors share,
// each piece writes its own rows of the turned plane and no others, also
// where the rows of that plane have padding between them, and the pieces
// together are the whole of it.
func TestRotatePieces(t *testing.T) {
	const w, h, pad = 203, 149, 5
	src := make([]byte, w*h)
	rand.New(rand.NewSource(1)).Read(src)
	kernels := map[int]func(dst []byte, dstride int, src []byte, sstride, w, h, j0, j1 int){
		90: turnRight, 180: turnOver, 270: turnLeft,
	}
	for _, d := range []int{90, 180, 270} {
		dw, dh := w, h
		if d != 180 {
			dw, dh = h, w
		}
		want := turnedPlane(src, w, w, h, d)
		stride := dw + pad
		dst := make([]byte, stride*dh)
		for i := range dst {
			dst[i] = 0xA5
		}
		for _, cut := range [][2]int{{0, 1}, {1, 9}, {9, 12}, {12, 76}, {76, 77}, {77, dh - 3}, {dh - 3, dh}} {
			before := bytes.Clone(dst)
			kernels[d](dst, stride, src, w, w, h, cut[0], cut[1])
			for y := range dh {
				row, was := dst[y*stride:(y+1)*stride], before[y*stride:(y+1)*stride]
				switch {
				case y < cut[0] || y >= cut[1]:
					if !bytes.Equal(row, was) {
						t.Fatalf("turn by %d, rows %d to %d: row %d was written", d, cut[0], cut[1]-1, y)
					}
				case !bytes.Equal(row[:dw], want[y*dw:(y+1)*dw]):
					t.Fatalf("turn by %d, rows %d to %d: row %d is not the row turned", d, cut[0], cut[1]-1, y)
				case !bytes.Equal(row[dw:], was[dw:]):
					t.Fatalf("turn by %d, rows %d to %d: the padding of row %d was written", d, cut[0], cut[1]-1, y)
				}
			}
		}
	}

	// A picture of the size a phone films is in many pieces, and a small
	// one in few.
	for _, c := range []struct{ w, h, d, least, most int }{
		{1920, 1080, 90, 30, 1 << 20}, {1920, 1080, 180, 30, 1 << 20}, {16, 16, 270, 3, 3}, {16, 16, 180, 3, 3},
	} {
		f := randomFrame(c.w, c.h, 2)
		out := codec.NewVideoFrame(c.w, c.h)
		if c.d != 180 {
			out = codec.NewVideoFrame(c.h, c.w)
		}
		cw, ch := f.ChromaSize()
		r := rotator{d: c.d}
		r.add(out.Y, out.YStride, f.Y, f.YStride, c.w, c.h)
		r.add(out.Cb, out.CStride, f.Cb, f.CStride, cw, ch)
		r.add(out.Cr, out.CStride, f.Cr, f.CStride, cw, ch)
		r.run()
		if n := len(r.pieces); n < c.least || n > c.most {
			t.Errorf("%dx%d by %d: %d pieces", c.w, c.h, c.d, n)
		}
		if !sameFrame(out, Rotate(f, c.d)) {
			t.Errorf("%dx%d by %d: a rotator of the test's own gives another picture", c.w, c.h, c.d)
		}
		if r.n != 0 || r.planes[0].src != nil || r.planes[2].dst != nil {
			t.Errorf("%dx%d by %d: the rotator still holds the planes it turned", c.w, c.h, c.d)
		}
	}
}

// TestRotateTogether: pictures turned by several goroutines at once, each
// large enough to be shared out among the processors, are each the picture
// one goroutine makes: no two share a rotator.
func TestRotateTogether(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	const each, rounds = 6, 20
	var srcs, wants [each]*codec.VideoFrame
	for i := range srcs {
		srcs[i] = randomFrame(640+16*i, 400-8*i, int64(40+i))
		wants[i] = Rotate(srcs[i], 90+90*(i%3))
	}
	failed := make(chan string, each)
	for i := range srcs {
		go func() {
			var into *codec.VideoFrame
			for range rounds {
				into = RotateInto(into, srcs[i], 90+90*(i%3))
				if !sameFrame(into, wants[i]) {
					failed <- fmt.Sprintf("picture %d, turned beside the others, is another picture", i)
					return
				}
			}
			failed <- ""
		}()
	}
	for range srcs {
		if s := <-failed; s != "" {
			t.Error(s)
		}
	}
}

// TestRotateAllocates: a picture large enough to go to two processors is
// turned without allocating, once the first has been. What is counted is
// every allocation of the process, as in TestScalerAllocates, and for the
// same reason the pictures are many and small.
func TestRotateAllocates(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	src := randomFrame(640, 480, 3)
	if src.Width*src.Height*3/2 < 2*minTurn {
		t.Fatal("the picture is too small for two processors")
	}
	var a, b, c *codec.VideoFrame
	run := func() {
		a = RotateInto(a, src, 90)
		b = RotateInto(b, src, 180)
		c = RotateInto(c, src, 270)
	}
	run()
	const runs = 500
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		run()
	}
	runtime.ReadMemStats(&after)
	if n := after.Mallocs - before.Mallocs; n >= runs/2 {
		t.Errorf("%d allocations in %d pictures turned three ways", n, runs)
	} else {
		t.Logf("%d allocations in %d pictures turned three ways", n, runs)
	}
}

// BenchmarkRotate times the turning of a whole picture, each into the frame
// of the one before as a clip's are: a quarter turn each way and a half
// turn, of the sizes a phone films; with the processors the machine has,
// and (/1) with one. The 4096 wide picture has rows a power of two apart,
// which is what a cache likes least in a quarter turn.
func BenchmarkRotate(b *testing.B) {
	for _, c := range []struct {
		name string
		w, h int
	}{
		{"2160p", 3840, 2160},
		{"1080p", 1920, 1080},
		{"4096x2160", 4096, 2160},
	} {
		src := randomFrame(c.w, c.h, 13)
		for _, d := range []int{90, 180, 270} {
			for _, procs := range []int{0, 1} {
				name := fmt.Sprintf("%s-%d", c.name, d)
				if procs > 0 {
					name = fmt.Sprintf("%s/%d", name, procs)
				}
				b.Run(name, func(b *testing.B) {
					if procs > 0 {
						defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
					}
					var into *codec.VideoFrame
					b.ReportAllocs()
					for b.Loop() {
						into = RotateInto(into, src, d)
					}
				})
			}
		}
	}
}
