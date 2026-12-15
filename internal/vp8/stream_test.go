package vp8

import (
	"bytes"
	"testing"
)

// The tests of this file write their streams themselves, a boolean at a
// time, so they need no encoder: frames whose macroblocks are all alike,
// which is enough to say what the picture must be.

// boolEncoder writes booleans as an encoder of the format does (RFC 6386
// section 7.3).
type boolEncoder struct {
	out    []byte
	rng    uint32
	bottom uint32
	count  int
}

func newBoolEncoder() *boolEncoder { return &boolEncoder{rng: 255, count: 24} }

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

// tree writes value with a tree, by the path that leads to it.
func (e *boolEncoder) tree(t []int8, p []uint8, value int) {
	var walk func(i int) bool
	walk = func(i int) bool {
		for bit := 0; bit < 2; bit++ {
			next := int(t[i+bit])
			if next <= 0 && -next != value {
				continue
			}
			mark := *e
			mark.out = append([]byte(nil), e.out...)
			e.bool(p[i>>1], bit)
			if next <= 0 || walk(next) {
				return true
			}
			*e = mark
		}
		return false
	}
	if !walk(0) {
		panic("value not in the tree")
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

// testFrame describes a frame of macroblocks that are all alike.
type testFrame struct {
	key        bool
	w, h       int // of a key frame
	hidden     bool
	quantizer  int
	ref        int // of a frame that is not a key frame: the frame every macroblock is a copy of, or refIntra
	dc         int // for macroblocks predicted within the frame: the one coefficient of each, -4 to 4
	golden     bool
	alt        bool
	keepLast   bool // the frame does not become the last frame
	copyGolden int
	copyAlt    int
	level      int // of the loop filter; 0 is none
	deltas     int // 1: the level is changed by delta for macroblocks predicted within the frame; 2: the changes are sent anew, and none of them is
	delta      int
	noSkip     bool // the frame has no flags for macroblocks without coefficients; not for copies
}

// write returns the frame as a stream holds it. mbw and mbh are the size of
// the stream's pictures in macroblocks.
func (f testFrame) write(mbw, mbh int) []byte {
	e, tok := newBoolEncoder(), newBoolEncoder()
	if f.key {
		e.literal(2, 0) // colour space, clamping
	}
	e.literal(1, 0)       // no segments
	e.literal(1, 0)       // the normal loop filter
	e.literal(6, f.level) // its level
	e.literal(3, 0)       // sharpness
	e.literal(1, b2i(f.deltas != 0))
	if f.deltas != 0 {
		// The changes of the level are sent anew: four by the reference
		// frame, the first of them for none, and four by the mode.
		e.literal(1, 1)
		for i := 0; i < 8; i++ {
			sent := i == 0 && f.deltas == 1
			e.literal(1, b2i(sent))
			if sent {
				e.literal(6, max(f.delta, -f.delta))
				e.literal(1, b2i(f.delta < 0))
			}
		}
	}
	e.literal(2, 0)           // one partition of coefficients
	e.literal(7, f.quantizer) // the quantizer
	e.literal(5, 0)           // and no differences from it
	if !f.key {
		e.literal(1, b2i(f.golden))
		e.literal(1, b2i(f.alt))
		if !f.golden {
			e.literal(2, f.copyGolden)
		}
		if !f.alt {
			e.literal(2, f.copyAlt)
		}
		e.literal(2, 0) // sign biases
	}
	e.literal(1, 1) // the probabilities are kept
	if !f.key {
		e.literal(1, b2i(!f.keepLast))
	}
	for i := range coeffUpdateProbs {
		for j := range coeffUpdateProbs[i] {
			for k := range coeffUpdateProbs[i][j] {
				for _, p := range coeffUpdateProbs[i][j][k] {
					e.bool(p, 0)
				}
			}
		}
	}
	e.literal(1, b2i(!f.noSkip)) // macroblocks may be skipped
	if !f.noSkip {
		e.literal(8, 200) // and how likely one is not
	}
	if !f.key {
		e.literal(8, 100) // how likely a macroblock is predicted within the frame
		e.literal(8, 150) // from the last frame
		e.literal(8, 90)  // from the golden frame, of the two others
		e.literal(2, 0)   // no new probabilities of the modes
		for i := range mvUpdateProbs {
			for _, p := range mvUpdateProbs[i] {
				e.bool(p, 0)
			}
		}
	}

	coded := b2i(f.dc != 0)
	for row := 0; row < mbh; row++ {
		for col := 0; col < mbw; col++ {
			intra := f.key || f.ref == refIntra
			if !f.noSkip {
				e.bool(200, b2i(!intra)) // a copy has no coefficients
			}
			switch {
			case f.key:
				e.tree(keyYModeTree[:], keyYModeProbs[:], predDC)
				e.tree(uvModeTree[:], keyUVModeProbs[:], predDC)
			case intra:
				e.bool(100, 0)
				e.tree(yModeTree[:], defaultYModeProbs[:], predDC)
				e.tree(uvModeTree[:], defaultUVModeProbs[:], predDC)
			default:
				e.bool(100, 1)
				e.bool(150, b2i(f.ref != refLast))
				if f.ref != refLast {
					e.bool(90, b2i(f.ref == refAlt))
				}
				// No motion: the first leaf of the tree, whose
				// probability goes by how many neighbours have none.
				n := 2*b2i(row > 0) + 2*b2i(col > 0) + b2i(row > 0 && col > 0)
				e.bool(mvCountsToProbs[n][0], 0)
			}
			if !intra {
				continue
			}
			// The block of luma DC coefficients: one coefficient, or none.
			p := &defaultCoeffProbs[1][0][coded*(b2i(row > 0)+b2i(col > 0))]
			if f.dc == 0 {
				tok.bool(p[0], 0)
			} else {
				tok.bool(p[0], 1)
				tok.bool(p[1], 1)
				next := 1
				if v := max(f.dc, -f.dc); v > 1 {
					next = 2
					tok.bool(p[2], 1)
					tok.bool(p[3], 0)
					tok.bool(p[4], b2i(v > 2))
					if v > 2 {
						tok.bool(p[5], v-3)
					}
				} else {
					tok.bool(p[2], 0)
				}
				tok.bool(128, b2i(f.dc < 0))
				tok.bool(defaultCoeffProbs[1][1][next][0], 0)
			}
			// No other coefficients: an end of block for each of the 16
			// luma blocks, which start at their second place, and the 8
			// chroma blocks.
			for i := 0; i < 16; i++ {
				tok.bool(defaultCoeffProbs[0][1][0][0], 0)
			}
			for i := 0; i < 8; i++ {
				tok.bool(defaultCoeffProbs[2][0][0][0], 0)
			}
		}
	}

	first := e.bytes()
	tag := b2i(!f.key) | b2i(!f.hidden)<<4 | len(first)<<5
	out := []byte{byte(tag), byte(tag >> 8), byte(tag >> 16)}
	if f.key {
		out = append(out, 0x9d, 0x01, 0x2a, byte(f.w), byte(f.w>>8), byte(f.h), byte(f.h>>8))
	}
	return append(append(out, first...), tok.bytes()...)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// step is how much one coefficient dc adds to the luma samples of a
// macroblock at the given quantizer: through the quantizer of the block of
// DC coefficients, its transform, and the transform of each luma block.
func step(dc, quantizer int) int {
	v := (dc*int(dcQ[quantizer])*2 + 3) >> 3
	return (v + 4) >> 3
}

// lumaOf returns the luma sample a frame of macroblocks made by testFrame
// has at macroblock (row, col) when it is predicted within the frame: every
// macroblock is the mean of its neighbours and one step more, so the
// samples rise by a step along each row and each column.
func lumaOf(row, col, step int) byte {
	return clamp(128 + (row+col+1)*step)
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
	pix, stride := f.Plane(0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if got, want := pix[y*stride+x], lumaOf(y/16, x/16, step); got != want {
				t.Fatalf("%s: luma at (%d, %d) is %d, want %d", name, x, y, got, want)
			}
		}
	}
	for i := 1; i < 3; i++ {
		pix, stride := f.Plane(i)
		for y := 0; y < (h+1)/2; y++ {
			for x := 0; x < (w+1)/2; x++ {
				if pix[y*stride+x] != 128 {
					t.Fatalf("%s: chroma at (%d, %d) is %d, want 128", name, x, y, pix[y*stride+x])
				}
			}
		}
	}
}

// TestKeyFrame decodes key frames with one coefficient in each macroblock
// and checks every sample.
func TestKeyFrame(t *testing.T) {
	for _, c := range []struct{ w, h, dc, q int }{
		{16, 16, 0, 20}, {48, 32, 1, 127}, {50, 35, -1, 127}, {64, 48, 2, 60}, {33, 17, 3, 90}, {40, 40, -4, 127}, {1, 1, 4, 0},
	} {
		d := NewDecoder()
		f, err := d.Decode(testFrame{key: true, w: c.w, h: c.h, dc: c.dc, quantizer: c.q}.write((c.w+15)/16, (c.h+15)/16))
		if err != nil {
			t.Fatalf("%dx%d: %v", c.w, c.h, err)
		}
		checkPicture(t, "key frame", f, c.w, c.h, step(c.dc, c.q))
	}
}

// TestReferenceFrames takes a stream through the three frames a frame can
// be a copy of: which of them a frame replaces, the copies between them,
// and a frame that is decoded and not shown.
func TestReferenceFrames(t *testing.T) {
	const w, h, q = 40, 24, 100
	d := NewDecoder()
	mbw, mbh := 0, 0
	decode := func(f testFrame) *Frame {
		t.Helper()
		f.quantizer = q
		if f.key {
			mbw, mbh = (f.w+15)/16, (f.h+15)/16
		}
		out, err := d.Decode(f.write(mbw, mbh))
		if err != nil {
			t.Fatal(err)
		}
		if f.hidden && out != nil {
			t.Fatal("a picture for a frame that is not shown")
		}
		return out
	}
	a, b, c := step(1, q), step(-2, q), step(3, q)
	checkPicture(t, "key frame", decode(testFrame{key: true, w: w, h: h, dc: 1}), w, h, a)
	// A frame that is not shown and becomes the altref frame only.
	decode(testFrame{ref: refIntra, dc: -2, hidden: true, alt: true, keepLast: true})
	checkPicture(t, "copy of the last frame", decode(testFrame{ref: refLast, keepLast: true}), w, h, a)
	checkPicture(t, "copy of the golden frame", decode(testFrame{ref: refGolden, keepLast: true}), w, h, a)
	checkPicture(t, "copy of the altref frame", decode(testFrame{ref: refAlt, keepLast: true}), w, h, b)
	// A third picture becomes the last frame; the altref frame is copied
	// to the golden frame.
	checkPicture(t, "third picture", decode(testFrame{ref: refIntra, dc: 3, copyGolden: 2}), w, h, c)
	checkPicture(t, "the golden frame, once the altref frame", decode(testFrame{ref: refGolden, keepLast: true}), w, h, b)
	checkPicture(t, "the last frame", decode(testFrame{ref: refLast, keepLast: true}), w, h, c)
	// The last frame is copied to the altref frame, and this frame, a copy
	// of the golden one, becomes the last.
	checkPicture(t, "copy of the golden frame", decode(testFrame{ref: refGolden, copyAlt: 1}), w, h, b)
	checkPicture(t, "the altref frame, once the last frame", decode(testFrame{ref: refAlt, keepLast: true}), w, h, c)
	checkPicture(t, "the last frame, once the golden frame", decode(testFrame{ref: refLast, keepLast: true}), w, h, b)
	// A key frame of another size replaces all three.
	checkPicture(t, "second key frame", decode(testFrame{key: true, w: 20, h: 30, dc: 2}), 20, 30, step(2, q))
	checkPicture(t, "copy of the golden frame", decode(testFrame{ref: refGolden}), 20, 30, step(2, q))
}

// TestCopiesBothWays gives the decoder a frame that copies the golden frame
// to the altref frame and the altref frame to the golden frame. The altref
// frame is copied first, as in the reference decoder, so both are then the
// picture the golden frame was.
func TestCopiesBothWays(t *testing.T) {
	const w, h, q = 40, 24, 100
	d := NewDecoder()
	decode := func(f testFrame) *Frame {
		t.Helper()
		f.quantizer = q
		out, err := d.Decode(f.write(3, 2))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	checkPicture(t, "key frame", decode(testFrame{key: true, w: w, h: h, dc: 1}), w, h, step(1, q))
	decode(testFrame{ref: refIntra, dc: -2, hidden: true, alt: true, keepLast: true})
	checkPicture(t, "golden frame", decode(testFrame{ref: refIntra, dc: 3, golden: true, keepLast: true}), w, h, step(3, q))
	checkPicture(t, "copy of the last frame", decode(testFrame{ref: refLast, keepLast: true, copyGolden: 2, copyAlt: 2}), w, h, step(1, q))
	checkPicture(t, "the golden frame", decode(testFrame{ref: refGolden, keepLast: true}), w, h, step(3, q))
	checkPicture(t, "the altref frame", decode(testFrame{ref: refAlt, keepLast: true}), w, h, step(3, q))
}

// TestPicturesOutlive holds a picture while the stream goes on: it must
// stay as it was until it is released.
func TestPicturesOutlive(t *testing.T) {
	d := NewDecoder()
	var held []*Frame
	var want [][]byte
	for i := 0; i < 12; i++ {
		f, err := d.Decode(testFrame{key: i%5 == 0, w: 32 + 16*(i/5), h: 32, ref: refIntra, dc: i%9 - 4, quantizer: 80}.write(2+i/5, 2))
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
	key := testFrame{key: true, w: 32, h: 32, dc: 1, quantizer: 50}.write(2, 2)
	inter := testFrame{ref: refLast, quantizer: 50}.write(2, 2)
	d := NewDecoder()
	if _, err := d.Decode(inter); err != ErrNoKeyFrame {
		t.Errorf("a frame before any key frame: %v, want ErrNoKeyFrame", err)
	}
	change := func(f []byte, at int, v byte) []byte {
		f = bytes.Clone(f)
		f[at] = v
		return f
	}
	for name, f := range map[string][]byte{
		"nothing":                  nil,
		"two bytes":                key[:2],
		"no size":                  key[:6],
		"wrong start code":         change(key, 4, 0),
		"no width":                 change(change(key, 6, 0), 7, 0),
		"too large":                change(change(change(change(key, 6, 0xff), 7, 0x3f), 8, 0xff), 9, 0x3f),
		"version 4":                change(key, 0, key[0]|4<<1),
		"first partition cut":      key[:12],
		"first partition past end": change(key, 2, 0xff),
	} {
		if out, err := d.Decode(f); err == nil {
			t.Errorf("%s: decoded", name)
			if out != nil {
				out.Release()
			}
		}
	}
	// A key frame of a new size that fails leaves nothing to predict from.
	if _, err := d.Decode(key); err != nil {
		t.Fatal(err)
	}
	larger := testFrame{key: true, w: 64, h: 64, quantizer: 50}.write(4, 4)
	if _, err := d.Decode(larger[:12]); err == nil {
		t.Fatal("a key frame cut short decoded")
	}
	if _, err := d.Decode(inter); err != ErrNoKeyFrame {
		t.Errorf("a frame after a key frame that failed: %v, want ErrNoKeyFrame", err)
	}
	f, err := d.Decode(key)
	if err != nil {
		t.Fatal(err)
	}
	checkPicture(t, "key frame after the refused ones", f, 32, 32, step(1, 50))
}
