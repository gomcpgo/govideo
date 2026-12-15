package vp9

import (
	"bytes"
	"errors"
	"testing"
)

// The tests of this file write their streams themselves, a bit and a
// boolean at a time, so they need no encoder: frames whose blocks are all
// alike, which is enough to say what the picture must be.

// bitWriter writes the uncompressed header.
type bitWriter struct {
	out []byte
	n   int
}

func (w *bitWriter) f(bits, v int) {
	for bits--; bits >= 0; bits-- {
		if w.n&7 == 0 {
			w.out = append(w.out, 0)
		}
		w.out[w.n>>3] |= byte(v>>bits&1) << (7 - w.n&7)
		w.n++
	}
}

// boolEncoder writes booleans as an encoder of the format does: the coder
// of VP8 (RFC 6386 section 7.3), which VP9 kept, after a marker that is
// zero.
type boolEncoder struct {
	out    []byte
	rng    uint32
	bottom uint32
	count  int
}

func newBoolEncoder() *boolEncoder {
	e := &boolEncoder{rng: 255, count: 24}
	e.bool(128, 0)
	return e
}

func (e *boolEncoder) carry() {
	for i := len(e.out) - 1; i >= 0; i-- {
		e.out[i]++
		if e.out[i] != 0 {
			break
		}
	}
}

func (e *boolEncoder) bool(prob uint8, v int) {
	split := 1 + (e.rng-1)*uint32(prob)>>8
	if v != 0 {
		e.bottom += split
		e.rng -= split
	} else {
		e.rng = split
	}
	for e.rng < 128 {
		e.rng <<= 1
		if e.bottom&(1<<31) != 0 {
			e.carry()
		}
		e.bottom <<= 1
		e.count--
		if e.count == 0 {
			e.out = append(e.out, byte(e.bottom>>24))
			e.bottom &= 1<<24 - 1
			e.count = 8
		}
	}
}

func (e *boolEncoder) literal(n, v int) {
	for n--; n >= 0; n-- {
		e.bool(128, v>>n&1)
	}
}

func (e *boolEncoder) bytes() []byte {
	c, v := e.count, e.bottom
	if v&(1<<(32-c)) != 0 {
		e.carry()
	}
	v <<= c & 7
	for c >>= 3; c > 0; c-- {
		v <<= 8
	}
	for i := 0; i < 4; i++ {
		e.out = append(e.out, byte(v>>24))
		v <<= 8
	}
	return e.out
}

// testFrame describes a frame of blocks of 64 by 64 samples that are all
// alike. Its width and height are multiples of 64, and at most 256.
type testFrame struct {
	key       bool
	w, h      int // of a frame that is predicted from itself alone
	hidden    bool
	intraOnly bool // predicted from itself alone, and not a key frame
	refresh   int  // which of the eight frames kept it replaces, a bit each (a key frame replaces all)
	from      int  // of a copy: which of the frames kept it is a copy of
	dc        int  // for blocks predicted within the frame: -1, 0 or 1, the one coefficient of each luma transform
	existing  int  // when not zero: the frame only shows frame existing-1 of those kept
}

// write returns the frame as a stream holds it. cols and rows are the size
// of the picture in blocks of 64.
func (f testFrame) write(cols, rows int) []byte {
	w := &bitWriter{}
	w.f(2, 2) // the marker of the format
	w.f(2, 0) // profile 0
	if f.existing != 0 {
		w.f(1, 1)
		w.f(3, f.existing-1)
		return w.out
	}
	w.f(1, 0)
	w.f(1, b2i(!f.key))
	w.f(1, b2i(!f.hidden))
	w.f(1, 0) // not error resilient
	intra := f.key || f.intraOnly
	if !f.key {
		if f.hidden {
			w.f(1, b2i(f.intraOnly))
		}
		w.f(2, 0) // no context is reset
	}
	if intra {
		w.f(24, 0x498342)
		if f.key {
			w.f(3, 2) // BT.709
			w.f(1, 0) // the range of video
		} else {
			w.f(8, f.refresh)
		}
		w.f(16, f.w-1)
		w.f(16, f.h-1)
		w.f(1, 0) // shown at its own size
	} else {
		w.f(8, f.refresh)
		for i := 0; i < 3; i++ {
			w.f(3, f.from)
			w.f(1, 0)
		}
		w.f(1, 1) // the size of the first reference frame
		w.f(1, 0) // shown at its own size
		w.f(1, 0) // vectors in quarters of a sample
		w.f(1, 0) // one filter for the frame:
		w.f(2, 1) // the regular one
	}
	// The probabilities are not kept and not adapted, so that every frame
	// here is read with the default ones (the vectors and the fixtures
	// from an encoder have the adapting).
	w.f(1, 0)
	w.f(1, 1)
	w.f(2, 0)   // in the first context
	w.f(6, 0)   // no loop filter
	w.f(3, 0)   // sharpness
	w.f(1, 0)   // no filter deltas
	w.f(8, 255) // the coarsest quantizer
	w.f(3, 0)   // and no differences from it
	w.f(1, 0)   // no segments
	w.f(1, 0)   // one row of tiles; a picture this narrow has one column
	// The second header: transforms of up to 32 by 32, and no changes to
	// the probabilities.
	h := newBoolEncoder()
	h.literal(2, 3)
	h.literal(1, 0)
	h.literal(4, 0) // no new coefficient probabilities for the four sizes
	updates := 3    // of the three skip probabilities
	if !intra {
		updates += 7*3 + 4 + 5*2 + 4*9 + 16*3 + 3 + 2*(1+10+1+10) + 2*(2*3+3)
	}
	for i := 0; i < updates; i++ {
		h.bool(252, 0)
	}
	second := h.bytes()
	w.f(16, len(second))
	for w.n&7 != 0 {
		w.f(1, 0)
	}

	// The tile.
	e := newBoolEncoder()
	p := defaultProbabilities()
	coded := b2i(f.dc != 0)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			above, left := b2i(r > 0), b2i(c > 0)
			if intra {
				e.bool(kfPartitionProbs[12][0], 0)              // one block
				e.bool(p.skip[(above+left)*(1-coded)], 1-coded) // with coefficients or without
				e.bool(kfYModeProbs[dcPred][dcPred][0], 0)      // predicted as the mean of its edges
				e.bool(kfUVModeProbs[dcPred][0], 0)             // its chroma too
				if f.dc == 0 {
					continue
				}
				// Four luma transforms with one coefficient each, of
				// size one; then two chroma transforms with none.
				for i := 0; i < 4; i++ {
					ctx := b2i(r > 0 || i >= 2) + b2i(c > 0 || i&1 == 1)
					q := &p.coef[3][0][0]
					e.bool(q[0][ctx][0], 1)
					e.bool(q[0][ctx][1], 1)
					e.bool(q[0][ctx][2], 0)
					e.bool(128, b2i(f.dc < 0))
					e.bool(q[coefband8x8plus[1]][1][0], 0)
				}
				e.bool(p.coef[3][1][0][0][0][0], 0)
				e.bool(p.coef[3][1][0][0][0][0], 0)
				continue
			}
			// A copy of the block at this place in a frame kept: no
			// coefficients, the first reference frame, no motion. The
			// contexts go by the blocks above and to the left, which are
			// such copies too.
			e.bool(p.partition[12][0], 0)
			e.bool(p.skip[above+left], 1)
			e.bool(p.isInter[0], 1)
			e.bool(p.singleRef[[3]int{2, 4, 4}[above+left]][0], 0)
			e.bool(p.interMode[[3]int{2, 1, 0}[above+left]][0], 0)
		}
	}
	return append(append(w.out, second...), e.bytes()...)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// step is how much one coefficient of size one adds to the samples of a
// luma transform of 32 by 32 at the coarsest quantizer: through the
// quantizer, halved for this size, and the two passes of the transform.
func step(dc int) int {
	v := int(round2(int64(dc*int(dcQLookup[255])/2)*11585, 14))
	v = int(round2(int64(v)*11585, 14))
	return int(round2(int64(v), 6))
}

func checkPicture(t *testing.T, name string, f *Frame, w, h, step int) {
	t.Helper()
	if f == nil {
		t.Fatalf("%s: no picture", name)
	}
	defer f.Release()
	if f.Width != w || f.Height != h {
		t.Fatalf("%s: picture of %dx%d, want %dx%d", name, f.Width, f.Height, w, h)
	}
	// Every transform is the mean of its neighbours and one step more, so
	// the samples rise by a step along each row and each column of them.
	pix, stride := f.Plane(0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if got, want := pix[y*stride+x], clip(int32(128+(y/32+x/32+1)*step)); got != want {
				t.Fatalf("%s: luma at (%d, %d) is %d, want %d", name, x, y, got, want)
			}
		}
	}
	for i := 1; i < 3; i++ {
		pix, stride := f.Plane(i)
		for y := 0; y < h/2; y++ {
			for x := 0; x < w/2; x++ {
				if pix[y*stride+x] != 128 {
					t.Fatalf("%s: chroma at (%d, %d) is %d, want 128", name, x, y, pix[y*stride+x])
				}
			}
		}
	}
}

// TestKeyFrame decodes key frames with one coefficient in each luma
// transform, or none, and checks every sample.
func TestKeyFrame(t *testing.T) {
	for _, c := range []struct{ w, h, dc int }{{64, 64, 0}, {128, 64, 1}, {64, 192, -1}, {256, 128, 1}} {
		d := NewDecoder()
		f, err := d.Decode(testFrame{key: true, w: c.w, h: c.h, dc: c.dc}.write(c.w/64, c.h/64))
		if err != nil {
			t.Fatalf("%dx%d: %v", c.w, c.h, err)
		}
		checkPicture(t, "key frame", f, c.w, c.h, step(c.dc))
	}
}

// TestReferenceFrames takes a stream through the frames a decoder keeps:
// which of them a frame replaces and which it is a copy of, a frame that is
// decoded and not shown, a frame that only shows one of those kept, and
// frames that travel in one packet.
func TestReferenceFrames(t *testing.T) {
	const w, h = 128, 64
	d := NewDecoder()
	decode := func(f testFrame) *Frame {
		t.Helper()
		out, err := d.Decode(f.write(w/64, h/64))
		if err != nil {
			t.Fatal(err)
		}
		if f.hidden && out != nil {
			t.Fatal("a picture for a frame that is not shown")
		}
		return out
	}
	up, down := step(1), step(-1)
	checkPicture(t, "key frame", decode(testFrame{key: true, w: w, h: h, dc: 1}), w, h, up)
	// A frame that is not shown and is kept as the third and the fourth.
	decode(testFrame{intraOnly: true, hidden: true, w: w, h: h, dc: -1, refresh: 0b1100})
	checkPicture(t, "copy of the first", decode(testFrame{from: 0}), w, h, up)
	checkPicture(t, "copy of the third", decode(testFrame{from: 2}), w, h, down)
	checkPicture(t, "the fourth, shown as it is", decode(testFrame{existing: 4}), w, h, down)
	// A copy of the fourth becomes the first; the second stays.
	checkPicture(t, "copy of the fourth", decode(testFrame{from: 3, refresh: 0b0001}), w, h, down)
	checkPicture(t, "the first", decode(testFrame{existing: 1}), w, h, down)
	checkPicture(t, "the second", decode(testFrame{existing: 2}), w, h, up)

	// Two frames in one packet: one that is not shown, and a copy of it.
	hidden := testFrame{intraOnly: true, hidden: true, w: w, h: h, refresh: 0b10000}.write(w/64, h/64)
	shown := testFrame{from: 4}.write(w/64, h/64)
	packet := append(append([]byte(nil), hidden...), shown...)
	marker := byte(0xc0 | 1<<3 | 1) // sizes of two bytes, two frames
	packet = append(packet, marker, byte(len(hidden)), byte(len(hidden)>>8), byte(len(shown)), byte(len(shown)>>8), marker)
	frames := Frames(packet)
	if len(frames) != 2 || !bytes.Equal(frames[0], hidden) || !bytes.Equal(frames[1], shown) {
		t.Fatalf("a packet of two frames was split in %d", len(frames))
	}
	if out, err := d.Decode(frames[0]); err != nil || out != nil {
		t.Fatalf("the frame that is not shown: %v, %v", out, err)
	}
	out, err := d.Decode(frames[1])
	if err != nil {
		t.Fatal(err)
	}
	checkPicture(t, "copy of the frame in the same packet", out, w, h, 0)
	if got := Frames(shown); len(got) != 1 || !bytes.Equal(got[0], shown) {
		t.Errorf("a packet of one frame was split in %d", len(got))
	}
}

// TestPicturesOutlive holds a picture while the stream goes on: it must
// stay as it was until it is released.
func TestPicturesOutlive(t *testing.T) {
	d := NewDecoder()
	var held []*Frame
	var want [][]byte
	for i := 0; i < 12; i++ {
		w := 64 + 64*(i/4)
		f, err := d.Decode(testFrame{key: true, w: w, h: 64, dc: i%3 - 1}.write(w/64, 1))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, f)
		want = append(want, picture(f))
	}
	for i, f := range held {
		if !bytes.Equal(picture(f), want[i]) {
			t.Errorf("picture %d changed while it was held", i)
		}
		f.Release()
	}
}

// TestRefused gives the decoder frames it must refuse, and checks that it
// goes on afterwards.
func TestRefused(t *testing.T) {
	key := testFrame{key: true, w: 64, h: 64, dc: 1}.write(1, 1)
	inter := testFrame{from: 0}.write(1, 1)
	d := NewDecoder()
	if _, err := d.Decode(inter); err != ErrNoKeyFrame {
		t.Errorf("a frame before any key frame: %v, want ErrNoKeyFrame", err)
	}
	if _, err := d.Decode(testFrame{existing: 3}.write(1, 1)); err != ErrNoKeyFrame {
		t.Errorf("showing a frame that was never decoded: %v, want ErrNoKeyFrame", err)
	}
	change := func(f []byte, at int, v byte) []byte {
		f = bytes.Clone(f)
		f[at] = v
		return f
	}
	var profile *ErrProfile
	if _, err := d.Decode(change(key, 0, key[0]|0x10)); !errors.As(err, &profile) || profile.Profile != 2 {
		t.Errorf("a frame of profile 2: %v, want ErrProfile", err)
	}
	for name, f := range map[string][]byte{
		"nothing":           nil,
		"one byte":          key[:1],
		"not VP9":           change(key, 0, key[0]&0x3f),
		"wrong sync code":   change(key, 2, 0),
		"header cut":        key[:8],
		"no second header":  key[:14],
		"second header cut": key[:16],
		// The width and the height, 16 bits each from the middle of the
		// fifth byte on, all ones.
		"too large": change(change(change(change(change(key, 4, key[4]|0x0f), 5, 0xff), 6, 0xff), 7, 0xff), 8, key[8]|0xf0),
	} {
		if out, err := d.Decode(f); err == nil {
			t.Errorf("%s: decoded", name)
			if out != nil {
				out.Release()
			}
		}
	}
	f, err := d.Decode(key)
	if err != nil {
		t.Fatal(err)
	}
	checkPicture(t, "key frame after the refused ones", f, 64, 64, step(1))
}
