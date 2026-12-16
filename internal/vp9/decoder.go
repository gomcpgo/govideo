package vp9

import (
	"errors"
	"fmt"

	"github.com/gomcpgo/govideo/internal/crew"
	"github.com/gomcpgo/govideo/internal/kernels"
)

// Sizes of blocks, as the stream numbers them: width by height in samples.
const (
	block4x4 = iota
	block4x8
	block8x4
	block8x8
	block8x16
	block16x8
	block16x16
	block16x32
	block32x16
	block32x32
	block32x64
	block64x32
	block64x64
)

// Prediction modes: those within a frame, then the four ways a block
// predicted from other frames gets its motion vector.
const (
	dcPred = iota
	vPred
	hPred
	d45Pred
	d135Pred
	d117Pred
	d153Pred
	d207Pred
	d63Pred
	tmPred
	nearestMV
	nearMV
	zeroMV
	newMV
)

// The frames a block can be predicted from. In the second place of a pair,
// zero means no second frame.
const (
	intraFrame = iota
	lastFrame
	goldenFrame
	altrefFrame
)

// Transform kinds (rows and columns each a cosine or a sine transform) and
// the modes of choosing a transform size.
const (
	dctDCT = iota
	adstDCT
	dctADST
	adstADST

	txSelect = 4
)

// Interpolation filters; switchable means each block names its own.
const (
	filterRegular = iota
	filterSmooth
	filterSharp
	filterBilinear
	filterSwitchable
)

// Segment features.
const (
	segQ = iota
	segFilter
	segRef
	segSkip
)

// border is the width of the edge kept around a plane. A block predicted
// from another frame of the same size starts at most 4 samples and its own
// width outside that frame (section 8.5.2.2) and the filter reads 3 before
// it and 4 after, so with blocks of 64 a read stays within 71 samples.
// (kernels.EightTap may read 16 samples for a narrower block, which starts
// that much nearer.)
const border = 80

// maxSamples bounds the luma samples of a frame. The format allows 65536 a
// side. (It is a variable for the fuzz test, which sets it lower.)
var maxSamples = 1 << 26

// ErrProfile is returned for a stream of a profile other than 0: more than
// 8 bits a sample, or chroma not at half the size both ways.
type ErrProfile struct{ Profile int }

func (e *ErrProfile) Error() string {
	return fmt.Sprintf("vp9: profile %d is not supported (profile 0 only: 8 bits, 4:2:0)", e.Profile)
}

// ErrNoKeyFrame is returned for a frame that depends on earlier ones that
// the decoder has not seen.
var ErrNoKeyFrame = errors.New("vp9: the frame refers to a frame that was not decoded")

// plane is one plane of a frame with an edge around it.
type plane struct {
	pix    []byte
	stride int
	origin int // where the sample at (0, 0) is
}

func newPlane(w, h int) plane {
	stride := w + 2*border
	return plane{pix: make([]byte, stride*(h+2*border)), stride: stride, origin: border*stride + border}
}

// extend fills everything outside the w by h samples of the picture with
// the nearest sample of it, which is what prediction from this frame reads
// there (section 8.5.2.4).
func (p *plane) extend(w, h int) {
	rows := len(p.pix) / p.stride
	for y := 0; y < h; y++ {
		row := p.pix[p.origin+y*p.stride-border:][:p.stride]
		l, r := row[border], row[border+w-1]
		for i := 0; i < border; i++ {
			row[i] = l
		}
		for i := border + w; i < p.stride; i++ {
			row[i] = r
		}
	}
	first := p.pix[border*p.stride:][:p.stride]
	last := p.pix[(border+h-1)*p.stride:][:p.stride]
	for y := 0; y < border; y++ {
		copy(p.pix[y*p.stride:][:p.stride], first)
	}
	for y := border + h; y < rows; y++ {
		copy(p.pix[y*p.stride:][:p.stride], last)
	}
}

// Frame is a decoded picture. It belongs to its decoder, which may predict
// later frames from it, and is valid until Release.
type Frame struct {
	Width, Height int
	FullRange     bool // the samples use all of 0 to 255, not the range of video
	planes        [3]plane
	bufW, bufH    int // what the planes were made for: whole superblocks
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

type motion struct{ row, col int16 }

// miInfo is what is kept of a block for each 8 by 8 samples it covers
// (section 6.4.4), for the blocks after it and for the loop filter.
type miInfo struct {
	skip     bool
	txSize   uint8
	uvTxSize uint8
	level    uint8 // of the loop filter
	size     uint8
	yMode    uint8
	segment  uint8
	interp   uint8
	ref      [2]uint8
	mv       [2]motion
	subMvs   [2][4]motion
	subModes [4]uint8
}

// Decoder decodes the frames of one VP9 stream, in order.
type Decoder struct {
	// What goes on from frame to frame.
	store     [8]*Frame // the reference frames
	free      []*Frame
	contexts  [4]probabilities
	saved     [4]bool // which of the contexts have been set
	sized     bool    // a frame size has been read
	fullRange bool    // as the last key frame states
	lastW     int
	lastH     int
	lastShow  bool
	lastKey   bool // the frame before this one was a key frame
	prevSeg   []uint8
	prevMi    []miInfo
	seg       struct {
		enabled, updateMap, temporal, abs bool
		treeProbs                         [7]uint8
		predProbs                         [3]uint8
		on                                [8][4]bool
		data                              [8][4]int
	}
	lf struct {
		level, sharpness int
		deltaEnabled     bool
		refDeltas        [4]int
		modeDeltas       [2]int
		lvl              [8][4][2]uint8         // the level by segment, reference frame and kind of mode
		limits           [64]kernels.EdgeLimits // of the filter, by its level
	}

	// The frame being decoded.
	hdr
	probs    probabilities
	cur      *Frame
	mi       []miInfo
	tileData [][]byte      // of each tile, row by row
	tiles    []tileDecoder // one for each column of tiles
	crew     crew.Crew     // decodes the columns, then filters the rows

	// What is remembered of the blocks above for choosing probabilities
	// (section 7.4).
	aboveNonzero   [3][]uint8 // by 4 samples: whether the transform block there had coefficients
	abovePartition []uint8
	aboveSegPred   []uint8
}

// hdr is what the two headers of a frame state.
type hdr struct {
	key, show, errorRes, intraOnly bool
	intra                          bool // a key frame or an intra-only frame
	resetContext                   int
	refreshFlags                   int
	refIdx                         [3]int
	signBias                       [4]bool
	highPrecision                  bool
	filter                         int
	refreshContext, parallel       bool
	contextIdx                     int
	width, height                  int
	miCols, miRows                 int
	usePrevMvs                     bool
	baseQ, yDC, uvDC, uvAC         int
	lossless                       bool
	tileColsLog2, tileRowsLog2     int
	txMode                         int
	refMode                        int // 0 one frame, 1 two frames, 2 by block
	compFixed                      uint8
	compVar                        [2]uint8
}

// NewDecoder returns a decoder at the start of a stream.
func NewDecoder() *Decoder { return &Decoder{} }

func (d *Decoder) unref(f *Frame) {
	f.refs--
	if f.refs == 0 && len(d.free) < 16 {
		d.free = append(d.free, f)
	}
}

// frame returns a frame to decode a picture of the current size into.
func (d *Decoder) frame() *Frame {
	w, h := (d.miCols+7)>>3<<6, (d.miRows+7)>>3<<6
	var f *Frame
	for i, c := range d.free {
		if c.bufW == w && c.bufH == h {
			f = c
			d.free = append(d.free[:i], d.free[i+1:]...)
			break
		}
	}
	if f == nil {
		f = &Frame{dec: d, bufW: w, bufH: h, planes: [3]plane{newPlane(w, h), newPlane(w/2, h/2), newPlane(w/2, h/2)}}
		if len(d.free) > 0 {
			d.free = d.free[1:] // of another size: the stream has moved on
		}
	}
	f.Width, f.Height, f.FullRange, f.refs = d.width, d.height, d.fullRange, 1
	return f
}

// Frames splits a packet into the frames it holds: a packet may be a
// "superframe", several frames with an index of their sizes at the end
// (annex B), as a frame that is not shown travels with the shown frame
// after it.
func Frames(packet []byte) [][]byte {
	n := len(packet)
	if n == 0 {
		return nil
	}
	marker := packet[n-1]
	if marker&0xe0 == 0xc0 {
		count := int(marker&7) + 1
		size := int(marker>>3&3) + 1
		index := 2 + count*size
		if n >= index && packet[n-index] == marker {
			var out [][]byte
			sizes := packet[n-index+1 : n-1]
			data := packet[:n-index]
			for i := 0; i < count; i++ {
				sz := 0
				for k := size - 1; k >= 0; k-- {
					sz = sz<<8 | int(sizes[i*size+k])
				}
				if sz > len(data) {
					return [][]byte{packet} // not an index after all
				}
				// A frame of no bytes is one the encoder dropped.
				if sz > 0 {
					out = append(out, data[:sz])
				}
				data = data[sz:]
			}
			return out
		}
	}
	return [][]byte{packet}
}

// Decode decodes one frame of the stream (not a superframe: see Frames). It
// returns the picture when the frame is one to show, and nil for a frame
// that only later frames are predicted from.
func (d *Decoder) Decode(data []byte) (*Frame, error) {
	r := &bitReader{data: data}
	show, err := d.uncompressedHeader(r)
	if err != nil {
		return nil, err
	}
	if show != nil {
		show.refs++
		return show, nil
	}
	size := r.f(16) // of the second header
	for r.pos&7 != 0 {
		r.bit()
	}
	rest := data[min(r.pos>>3, len(data)):]
	if r.over || size == 0 || size > len(rest) {
		return nil, errShort
	}
	d.probs = d.contexts[d.contextIdx]
	if !d.saved[d.contextIdx] {
		return nil, ErrNoKeyFrame
	}
	if err := d.compressedHeader(rest[:size]); err != nil {
		return nil, err
	}

	d.cur = d.frame()
	if n := d.miCols * d.miRows; len(d.mi) != n {
		d.mi = make([]miInfo, n)
	}
	err = d.decodeTiles(rest[size:])
	if err != nil {
		d.unref(d.cur)
		d.cur = nil
		return nil, err
	}
	if d.lf.level != 0 {
		d.loopFilter()
	}
	cur := d.cur
	d.cur = nil
	cur.planes[0].extend(d.width, d.height)
	cur.planes[1].extend((d.width+1)/2, (d.height+1)/2)
	cur.planes[2].extend((d.width+1)/2, (d.height+1)/2)

	// The probabilities the frames after this one start from (section
	// 6.1.2): those this frame started from, drawn towards what was read.
	if !d.errorRes && !d.parallel {
		seen := &d.tiles[0].counts
		for i := range d.tiles[1:] {
			seen.add(&d.tiles[1+i].counts)
		}
		start := &d.contexts[d.contextIdx]
		tx, skip := d.probs.tx, d.probs.skip
		d.probs = *start
		d.probs.tx, d.probs.skip = tx, skip
		factor := uint32(112)
		if !d.intra && d.lastKey {
			factor = 128
		}
		d.probs.adaptCoef(seen, factor)
		if !d.intra {
			d.probs.tx, d.probs.skip = start.tx, start.skip
			d.probs.adaptOthers(seen, d.filter == filterSwitchable, d.txMode == txSelect, d.highPrecision)
		}
	}
	if d.refreshContext {
		d.contexts[d.contextIdx] = d.probs
		d.saved[d.contextIdx] = true
	}

	if d.seg.enabled && d.seg.updateMap {
		for i := range d.mi {
			d.prevSeg[i] = d.mi[i].segment
		}
	}
	for i := 0; i < 8; i++ {
		if d.refreshFlags>>i&1 == 1 {
			cur.refs++
			if d.store[i] != nil {
				d.unref(d.store[i])
			}
			d.store[i] = cur
		}
	}
	d.mi, d.prevMi = d.prevMi, d.mi
	d.lastKey = d.key
	if d.show {
		return cur, nil // with the reference this function held
	}
	d.unref(cur)
	return nil, nil
}
