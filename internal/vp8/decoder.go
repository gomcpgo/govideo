package vp8

import (
	"errors"

	"github.com/gomcpgo/govideo/internal/crew"
)

// Prediction modes of a macroblock, as the trees of tables.go name them:
// the four ways of predicting a whole block from its edges, predB for a
// luma block predicted in sixteen parts, and after those the modes of a
// block predicted from another frame.
const (
	predDC = iota
	predV
	predH
	predTM
	predB
	mvNearest
	mvNear
	mvZero
	mvNew
	mvSplit
)

// Prediction modes of one of the sixteen parts of a luma block, and after
// them the ways one part of a split block gets its motion vector.
const (
	bDC = iota
	bTM
	bVE
	bHE
	bLD
	bRD
	bVR
	bVL
	bHD
	bHU
	subLeft
	subAbove
	subZero
	subNew
)

// The frames a macroblock can be predicted from. refIntra is the frame
// being decoded.
const (
	refIntra = iota
	refLast
	refGolden
	refAlt
)

// The widths of the edge kept around a reference plane. A block is at most
// 16 samples wide and the filter reads 2 before it and 3 after, 5 after as
// kernels.EightTap reads it, so a block that lies wholly outside, moved to
// just outside (see motion), stays within 21 samples of the picture before
// it and 23 after, 13 and 15 in a chroma plane. A vector version reads 16
// samples from each place whatever the block's width, and what it reads past
// the edge of a row is the next row's edge, which it gives no use.
const (
	lumaBorder   = 32
	chromaBorder = 16
)

// maxSamples bounds the luma samples of a frame, whole macroblocks counted.
// The format allows 16383 a side; nothing asks for that, and each frame of
// such a stream would take 400 MB.
const maxSamples = 1 << 26

var (
	// ErrNoKeyFrame is returned for a frame that depends on earlier ones
	// when no key frame has been decoded.
	ErrNoKeyFrame = errors.New("vp8: no key frame before this frame")
	errShort      = errors.New("vp8: frame is cut short")
)

// plane is one plane of a frame with an edge around it.
type plane struct {
	pix    []byte
	stride int
	origin int // where the sample at (0, 0) is
	w, h   int // whole macroblocks, without the edge
	border int
}

func newPlane(w, h, border int) plane {
	stride := w + 2*border
	return plane{pix: make([]byte, stride*(h+2*border)), stride: stride, origin: border*stride + border, w: w, h: h, border: border}
}

// extend fills the edge with the nearest sample of the picture, which is
// what a motion vector that points outside reads: what the reference
// decoder puts together for a block that reaches past the picture.
func (p *plane) extend() {
	b := p.border
	for y := 0; y < p.h; y++ {
		row := p.pix[p.origin+y*p.stride-b:][:p.stride]
		l, r := row[b], row[b+p.w-1]
		for i := 0; i < b; i++ {
			row[i], row[b+p.w+i] = l, r
		}
	}
	first := p.pix[p.origin-b:][:p.stride]
	last := p.pix[p.origin+(p.h-1)*p.stride-b:][:p.stride]
	for y := 1; y <= b; y++ {
		copy(p.pix[p.origin-b-y*p.stride:][:p.stride], first)
		copy(p.pix[p.origin-b+(p.h-1+y)*p.stride:][:p.stride], last)
	}
}

// Frame is a decoded picture. It belongs to its decoder, which may predict
// later frames from it, and is valid until Release.
type Frame struct {
	Width, Height int
	planes        [3]plane
	refs          int // the decoder's references to it, and the caller's
	dec           *Decoder
}

// Plane returns plane i of the picture (0 luma, 1 and 2 chroma, of half the
// size rounded up) from its first sample, and the distance between rows.
func (f *Frame) Plane(i int) (pix []byte, stride int) {
	p := &f.planes[i]
	return p.pix[p.origin:], p.stride
}

// Release gives the picture back to the decoder. It is called once for
// every frame Decode returns.
func (f *Frame) Release() { f.dec.unref(f) }

type motion struct{ x, y int16 }

// mbInfo is what later macroblocks and the loop filter need of a macroblock.
// The segment is kept from frame to frame.
type mbInfo struct {
	yMode, uvMode uint8
	segment       uint8
	ref           uint8
	skip          bool
	coded         bool // some coefficient of it was read
	mv            motion
	modes         [16]uint8  // of the parts, when yMode is predB
	mvs           [16]motion // of the parts, when yMode is mvSplit
}

// probabilities are the tables that go on from frame to frame.
type probabilities struct {
	coeff  [4][8][3][11]uint8
	mv     [2][19]uint8
	yMode  [4]uint8
	uvMode [3]uint8
}

// The filters between samples as kernels.EightTap takes them: the six
// weights, from two samples before the place on, then two of none.
var sixtapTaps, bilinearTaps = eightTaps(&sixtapFilters), eightTaps(&bilinearFilters)

func eightTaps(f *[8][6]int16) (t [8][8]int16) {
	for i := range f {
		copy(t[i][:], f[i][:])
	}
	return t
}

// Decoder decodes the frames of one VP8 stream, in order.
type Decoder struct {
	width, height int
	mbw, mbh      int
	filters       *[8][8]int16
	fullPixel     bool

	key bool
	seg struct {
		enabled, updateMap, abs bool
		treeProbs               [3]uint8
		quant, level            [4]int
	}
	lf struct {
		simple              bool
		level, sharpness    int
		deltas              bool
		refDelta, modeDelta [4]int
	}
	dequant     [4][3][2]int32 // by segment: luma, chroma, the block of luma DCs; each DC then AC
	signBias    [4]bool
	skipEnabled bool
	probSkip    uint8
	probIntra   uint8
	probLast    uint8
	probGolden  uint8
	probs       probabilities

	refreshEntropy, refreshLast bool
	refreshGolden, refreshAlt   bool
	copyGolden, copyAlt         int
	saved                       probabilities // probs as they were, when this frame's are not kept

	first  boolDecoder
	parts  [8]boolDecoder // the coefficients; a row of macroblocks reads one of them
	nparts int

	ref  [4]*Frame // by refLast, refGolden, refAlt
	free []*Frame

	mbs   []mbInfo   // with a row above and a column to the left that stay zero
	above [][9]uint8 // whether the blocks above had coefficients, by column

	crew     crew.Crew
	workers  []rowDecoder
	residues [][]residue     // of the rows read and not yet made, which take them in turn
	unmade   chan struct{}   // holds something for each of those rows
	read     []chan struct{} // by row: something when it has been read
	steps    []chan struct{} // by row: something for each step done (makeRow)
}

// NewDecoder returns a decoder at the start of a stream.
func NewDecoder() *Decoder { return &Decoder{} }

func (d *Decoder) unref(f *Frame) {
	f.refs--
	if f.refs == 0 && f.planes[0].w == d.mbw*16 && f.planes[0].h == d.mbh*16 {
		d.free = append(d.free, f)
	}
}

// frame returns a frame to decode into.
func (d *Decoder) frame() *Frame {
	var f *Frame
	if n := len(d.free); n > 0 {
		f = d.free[n-1]
		d.free = d.free[:n-1]
	} else {
		w, h := d.mbw*16, d.mbh*16
		f = &Frame{dec: d, planes: [3]plane{newPlane(w, h, lumaBorder), newPlane(w/2, h/2, chromaBorder), newPlane(w/2, h/2, chromaBorder)}}
	}
	f.Width, f.Height, f.refs = d.width, d.height, 1
	return f
}

// resize prepares the decoder for a key frame of w by h.
func (d *Decoder) resize(w, h int) error {
	mbw, mbh := (w+15)/16, (h+15)/16
	if mbw*mbh*256 > maxSamples {
		return errors.New("vp8: picture too large")
	}
	d.width, d.height = w, h
	if mbw == d.mbw && mbh == d.mbh {
		return nil
	}
	// Frames of the old size are of no use, to predict from least of all:
	// should this key frame fail, the frames after it must find none.
	d.mbw, d.mbh = mbw, mbh
	d.free, d.ref = nil, [4]*Frame{}
	d.mbs = make([]mbInfo, (mbw+1)*(mbh+1))
	d.above = make([][9]uint8, mbw)
	d.residues = nil
	d.read, d.steps = make([]chan struct{}, mbh), make([]chan struct{}, mbh)
	for i := range mbh {
		d.read[i], d.steps[i] = make(chan struct{}, 1), make(chan struct{}, mbw+1)
	}
	return nil
}

// Decode decodes one frame of the stream. It returns the picture when the
// frame is one to show, and nil for a frame that only later frames are
// predicted from.
func (d *Decoder) Decode(data []byte) (*Frame, error) {
	if len(data) < 3 {
		return nil, errShort
	}
	tag := int(data[0]) | int(data[1])<<8 | int(data[2])<<16
	d.key = tag&1 == 0
	version := tag >> 1 & 7
	show := tag>>4&1 == 1
	firstSize := tag >> 5
	data = data[3:]
	if version > 3 {
		return nil, errors.New("vp8: unknown version of the format")
	}
	if d.key {
		if len(data) < 7 {
			return nil, errShort
		}
		if data[0] != 0x9d || data[1] != 0x01 || data[2] != 0x2a {
			return nil, errors.New("vp8: no start code in a key frame")
		}
		// The two bits above each size ask the player to enlarge the
		// picture; they do not change what is decoded.
		w := int(data[3]) | int(data[4]&0x3f)<<8
		h := int(data[5]) | int(data[6]&0x3f)<<8
		data = data[7:]
		if w == 0 || h == 0 {
			return nil, errors.New("vp8: picture of no size")
		}
		if err := d.resize(w, h); err != nil {
			return nil, err
		}
		d.filters, d.fullPixel = &sixtapTaps, version == 3
		if version != 0 {
			d.filters = &bilinearTaps
		}
	} else if d.ref[refLast] == nil {
		return nil, ErrNoKeyFrame
	}
	if firstSize > len(data) {
		return nil, errShort
	}
	b := &d.first
	b.init(data[:firstSize])
	if err := d.header(b, data[firstSize:]); err != nil {
		return nil, err
	}

	cur := d.frame()
	d.edges(cur)
	for i := range d.above {
		d.above[i] = [9]uint8{}
	}
	d.decodeRows(cur)
	for i := range cur.planes {
		cur.planes[i].extend()
	}
	if !d.refreshEntropy {
		d.probs = d.saved
	}

	// The altref frame is copied first, so a frame that copies each of the
	// two into the other leaves both as the golden frame was: the order of
	// the reference decoder. ffmpeg's decoder exchanges them (release 9.0.1,
	// seen 2026-12-15); no encoder is known to write such a frame.
	switch d.copyAlt {
	case 1:
		d.set(refAlt, d.ref[refLast])
	case 2:
		d.set(refAlt, d.ref[refGolden])
	}
	switch d.copyGolden {
	case 1:
		d.set(refGolden, d.ref[refLast])
	case 2:
		d.set(refGolden, d.ref[refAlt])
	}
	if d.refreshGolden {
		d.set(refGolden, cur)
	}
	if d.refreshAlt {
		d.set(refAlt, cur)
	}
	if d.refreshLast {
		d.set(refLast, cur)
	}
	if show {
		return cur, nil // with the reference this function held
	}
	d.unref(cur)
	return nil, nil
}

// set makes f the reference frame of kind i.
func (d *Decoder) set(i int, f *Frame) {
	f.refs++
	if d.ref[i] != nil {
		d.unref(d.ref[i])
	}
	d.ref[i] = f
}

// edges writes, around the frame to be decoded, what prediction within the
// frame reads where there is no picture: 127 above the first row and 129
// left of the first column, and 127 at the corner (RFC 6386 section 12.2).
func (d *Decoder) edges(f *Frame) {
	for i := range f.planes {
		p := &f.planes[i]
		above := p.pix[p.origin-p.stride-1:][:p.w+5]
		for k := range above {
			above[k] = 127
		}
		for y := 0; y < p.h; y++ {
			p.pix[p.origin+y*p.stride-1] = 129
		}
	}
}
