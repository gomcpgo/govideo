//go:build windows && (amd64 || arm64)

package oscodec

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/codechdr"
	"github.com/gomcpgo/govideo/internal/kernels"
)

// --- decode ------------------------------------------------------------------

// layout is how the decoder's output type lays a picture out in a buffer:
// two planes one after the other, luma and then the two chroma interleaved,
// each row stride bytes long, of which the picture is a part.
type layout struct {
	deep           bool // P010: samples of 16 bits; else NV12
	stride, rows   int  // bytes in a row, and rows of luma in the buffer
	x, y, w, h     int  // the picture within the coded frame
	matrix         int
	fullRange      bool
	size           int // bytes of a buffer
	codedW, codedH int
}

// mfVideoDecoder is a Media Foundation decoder and the stream it is
// decoding. The decoder puts the pictures in presentation order itself, so
// it gives a picture some packets after the one that holds it, and the last
// ones at Flush.
type mfVideoDecoder struct {
	t       *transform
	cfg     VideoConfig
	lenSize int
	params  []byte // the parameter sets, to go before the next sample
	data    []byte

	used, restarted, failed bool
	// dead is the error that ended the transform: one whose output could not
	// be set is not asked for anything again, because a decoder in that state
	// has been seen to wait without end when asked for output.
	dead error
	// dev is the graphics device the transform was given, and decodes on
	// where it can; nil for a decoder in software (mfd3d_windows.go).
	dev *device

	// times maps the time a sample was given under to the presentation time
	// of its packet: a sample's time is in units of 100 ns, and a packet's
	// is wanted back to the nanosecond.
	times map[int64]time.Duration

	// hold is how many pictures may keep a texture of the transform's own.
	hold int

	mu     sync.Mutex
	lay    *layout
	free   []sample  // output buffers of lay.size bytes that hold no picture
	stages []texture // staging textures that hold no picture
	live   map[*mfPicture]struct{}
	out    []codec.TimedPicture
	// held are the pictures that keep a texture of a transform's own, the
	// oldest first, and streak counts the pictures last released that had
	// each been read (mfd3d_windows.go).
	held   []*mfPicture
	streak int
}

// The transform is asked for askedSamples textures beyond its needs, and
// heldPictures pictures at most keep one: fewer than asked for, and fewer
// than the six that both decoders were measured to spare when asked for
// none, because a transform that has none left waits without end. A video
// stream looks at four pictures at a time at most.
const (
	askedSamples = 6
	heldPictures = 4
)

// NewVideoDecoder returns a Media Foundation decoder for an H.264 or HEVC
// stream; HEVC needs the HEVC Video Extensions to be installed. It decodes
// on the graphics processor where the machine has one that decodes the
// stream, and in software otherwise or when c.Software asks for that; the
// pictures are the same either way. They come back as 8-bit 4:2:0 unless
// c.Deep asks for 10 bits (see VideoConfig).
func NewVideoDecoder(c VideoConfig) (codec.VideoStreamDecoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	if c.Codec != "h264" && c.Codec != "hevc" {
		return nil, ErrUnsupported
	}
	d := &mfVideoDecoder{times: map[int64]time.Duration{}, live: map[*mfPicture]struct{}{}}
	if err := d.start(c); err != nil {
		return nil, err
	}
	if err := d.open(); err != nil {
		return nil, err
	}
	return d, nil
}

// streamParameters returns the parameter sets of a stream as a byte stream,
// or an error for a stream the decoder would not decode: the H.264 decoder
// of Windows has the profiles of 8 bits and 4:2:0 only, and fails at the
// first sample of any other, so those are refused here, by name. The HEVC
// decoder has 4:2:0 in 8 and 10 bits. There the profile does not tell: the
// range extensions hold streams of those formats too, which decode.
func streamParameters(c VideoConfig) ([]byte, error) {
	params, err := parameterSets(c.Codec, c.Record)
	if err != nil {
		return nil, err
	}
	if c.Codec == "h264" {
		// profile_idc (H.264 Annex A): High 10, High 4:2:2, High 4:4:4
		// Predictive and CAVLC 4:4:4 Intra.
		if name := map[byte]string{110: "High 10", 122: "High 4:2:2", 244: "High 4:4:4 Predictive", 44: "CAVLC 4:4:4 Intra"}[c.Record[1]]; name != "" {
			return nil, &unsupportedError{"the H.264 decoder of Windows does not decode the " + name + " profile"}
		}
	}
	if c.Codec == "hevc" {
		if v, err := codechdr.ParseHVCC(c.Record); err == nil && (v.Chroma != "4:2:0" || v.BitDepth > 10) {
			return nil, &unsupportedError{fmt.Sprintf("the HEVC decoder of Windows decodes 4:2:0 in 8 and 10 bits only, and this stream is %s in %d bits", v.Chroma, v.BitDepth)}
		}
	}
	return params, nil
}

// start readies the decoder's state for the first sample of stream c.
func (d *mfVideoDecoder) start(c VideoConfig) error {
	params, err := streamParameters(c)
	if err != nil {
		return err
	}
	d.cfg, d.lenSize, d.params = c, nalLengthSize(c), params
	d.restarted, d.failed = false, false
	clear(d.times)
	return nil
}

// open makes the transform for the stream of d.cfg: one that decodes on the
// graphics processor if the machine has one for the stream, and else, or if
// software was asked for, one that decodes in software. The graphics
// processor refuses what is beyond it when the stream is described to it (a
// picture of 7680x4320 in H.264, which the software decoder takes), so the
// second is tried whenever the first could not be opened.
//
// Small pictures stay in software: below 640x360 a picture is decoded there
// in about a millisecond, and the graphics device, which takes a third of a
// second to make and on some adapters over a second, is not worth making
// for them.
func (d *mfVideoDecoder) open() error {
	const small = 640 * 360
	if c := d.cfg; !c.Software && (c.Width < 1 || c.Height < 1 || c.Width*c.Height >= small) {
		err := d.openOn(true)
		if err == nil || d.dev == nil {
			return err
		}
	}
	return d.openOn(false)
}

// openOn makes the transform, with the graphics device if graphics is true
// and the transform takes it. d.dev says afterwards whether it did, also
// when the transform could then not be opened.
func (d *mfVideoDecoder) openOn(graphics bool) error {
	c := d.cfg
	d.dead = nil
	var t *transform
	var err error
	subtype := &videoFormatH264
	if c.Codec == "hevc" {
		subtype = &videoFormatHEVC
		if t, err = findTransform(&categoryVideoDecoder, &mediaTypeVideo, subtype); err != nil {
			if errors.Is(err, ErrUnsupported) {
				err = &unsupportedError{"Windows has no HEVC decoder until the HEVC Video Extensions are installed"}
			}
			return err
		}
	} else if t, err = newTransform(&clsidH264Decoder); err != nil {
		return err
	}
	if graphics {
		if d.dev = t.useGraphics(); d.dev != nil && t.askSamples(askedSamples) {
			d.hold = heldPictures
		}
	}
	const mixedInterlace = 7 // MFVideoInterlace_MixedInterlaceOrProgressive
	attrs := []attr{aGUID(&mtMajorType, &mediaTypeVideo), aGUID(&mtSubtype, subtype), a32(&mtInterlaceMode, mixedInterlace)}
	if c.Width > 0 && c.Height > 0 && c.Width < 1<<16 && c.Height < 1<<16 {
		attrs = append(attrs, a64(&mtFrameSize, uint32(c.Width), uint32(c.Height)))
	}
	in, err := newMediaType(attrs...)
	if err != nil {
		t.close()
		return err
	}
	if hr := t.setInput(in); failed(hr) {
		t.close()
		return mfErr("opening the "+c.Codec+" decoder", hr)
	}
	d.t = t
	// Low latency: a picture comes out with the packet that completes it,
	// or as soon as its turn comes, and not a fixed count of pictures
	// later. Without it the decoder holds as many pictures back as the
	// stream's level allows it to reorder, whether or not the stream
	// reorders any. A decoder that refuses the mode still works; its
	// pictures come later, the last of them at Flush.
	//
	// Only for H.264: the HEVC decoder gives its pictures promptly without
	// it, and with it gave none at all for streams of 3840x2160 (two files
	// of the corpus; SPEC §14.1).
	var own *comObject
	if hr := t.mft.call(slotGetAttributes, uintptr(unsafe.Pointer(&own))); c.Codec == "h264" && !failed(hr) && own != nil {
		own.call(slotSetUINT32, uintptr(unsafe.Pointer(&lowLatency)), 1)
		own.release()
	}
	if err := d.negotiate(); err != nil {
		d.shut()
		return err
	}
	t.message(msgBeginStream)
	t.message(msgStartOfStream)
	stats.sessions.Add(1)
	d.used = false
	return nil
}

// negotiate chooses the decoder's output format, NV12 or P010, and reads
// how pictures lie in its buffers. It is called again whenever the decoder
// says that its output has changed, which it does once it has read the
// stream's parameter sets.
func (d *mfVideoDecoder) negotiate() error {
	is := func(want *guid) func(mt *comObject) bool {
		return func(mt *comObject) bool {
			sub, _ := getGUID(mt, &mtSubtype)
			return sub == *want
		}
	}
	// A decoder asked for 10 bits may only have 8 (the stream has no more),
	// and one asked for 8 only 10 (the HEVC decoder does not reduce them).
	first, second := &videoFormatNV12, &videoFormatP010
	if d.cfg.Deep {
		first, second = second, first
	}
	mt, err := d.t.chooseOutput(is(first))
	if err != nil {
		if mt, err = d.t.chooseOutput(is(second)); err != nil {
			return err
		}
	}
	defer mt.release()
	l := &layout{matrix: d.cfg.Matrix}
	sub, _ := getGUID(mt, &mtSubtype)
	l.deep = sub == videoFormatP010
	w, h, _ := get64(mt, &mtFrameSize)
	if w < 1 || h < 1 || w > 1<<15 || h > 1<<15 {
		return fmt.Errorf("oscodec: decoder returned a %dx%d frame", w, h)
	}
	l.codedW, l.codedH = int(w), int(h)
	l.w, l.h, l.rows = int(w), int(h), int(h)
	// The picture is the part of the coded frame that this names, if it
	// names one. MFVideoArea: two offsets, each a fraction of 16 bits and
	// then a whole number of 16, and a size of two numbers of 32.
	if a := getBlob(mt, &mtMinimumAperture, 64); len(a) >= 16 {
		x, y := int(a[2])|int(a[3])<<8, int(a[6])|int(a[7])<<8
		aw := int(a[8]) | int(a[9])<<8 | int(a[10])<<16 | int(a[11])<<24
		ah := int(a[12]) | int(a[13])<<8 | int(a[14])<<16 | int(a[15])<<24
		if aw > 0 && ah > 0 && x+aw <= l.w && y+ah <= l.h {
			l.x, l.y, l.w, l.h = x, y, aw, ah
		}
	}
	bytes := 1
	if l.deep {
		bytes = 2
	}
	l.stride = l.codedW * bytes
	if s, ok := get32(mt, &mtDefaultStride); ok && int32(s) >= int32(l.stride) && s < 1<<20 {
		l.stride = int(s)
	}
	l.size = l.stride * (l.rows + (l.rows+1)/2)
	if l.matrix == 0 {
		l.matrix = 2 // unspecified
		if m, ok := get32(mt, &mtYUVMatrix); ok {
			// MFVideoTransferMatrix: BT.709, BT.601, and BT.2020 at 10 and 12 bits.
			l.matrix = map[uint32]int{1: 1, 2: 6, 4: 9, 5: 9}[m]
			if l.matrix == 0 {
				l.matrix = 2
			}
		}
	}
	if r, ok := get32(mt, &mtNominalRange); ok {
		l.fullRange = r == 1 // MFNominalRange_0_255
	}
	if err := d.t.prepare(0); err != nil {
		return err
	}
	// prepare made a sample for the output; the pictures have their own.
	d.t.out.release()
	d.mu.Lock()
	for i := range d.free {
		d.free[i].release()
	}
	d.free, d.lay = d.free[:0], l
	d.mu.Unlock()
	return nil
}

// shut ends the transform, if there is one. Pictures already handed out
// stay valid: each holds its own sample.
func (d *mfVideoDecoder) shut() {
	if d.t == nil {
		return
	}
	d.t.close()
	d.t = nil
	d.mu.Lock()
	for i := range d.free {
		d.free[i].release()
	}
	d.free = d.free[:0]
	for _, st := range d.stages {
		st.t.release()
	}
	d.stages = d.stages[:0]
	d.mu.Unlock()
}

// Restart makes the decoder ready for another stream, as a decoder newly
// opened for c would be, and reports whether it could: when it is in good
// order and the stream is of the same codec and depth of output. The
// pictures of the stream before are released.
//
// A decoder that has decoded something is kept only if the new stream then
// begins with a picture that clears the decoder's reference pictures (see
// cleanStart); otherwise the first Decode opens a new one in its place.
// Either way the caller has a working decoder.
func (d *mfVideoDecoder) Restart(c VideoConfig) bool {
	if d.t == nil || d.failed || c.Codec != d.cfg.Codec || c.Deep != d.cfg.Deep || c.Software != d.cfg.Software {
		return false
	}
	if _, err := streamParameters(c); err != nil {
		return false
	}
	if hr := d.t.message(msgFlush); failed(hr) {
		return false
	}
	d.releaseAll()
	d.start(c)
	d.restarted = true
	return true
}

// mfPicture is a decoded picture: the sample the decoder wrote it to, or for
// a picture decoded on the graphics processor the transform's sample with
// its texture, until the picture is copied, and then the staging texture it
// was copied to.
type mfPicture struct {
	d   *mfVideoDecoder
	lay *layout
	s   *comObject // nil once released, and for a picture in a staging texture
	own sample     // the sample, when it is one of the decoder's buffers
	tex texture    // the staging texture, when the picture is in one
	// g is the device of a picture decoded on the graphics processor. held
	// says that s still has the transform's texture, bad why that could not
	// be copied, and read that the picture has been read.
	g    *device
	held bool
	bad  error
	read bool
}

func (p *mfPicture) Release() {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	p.release()
}

// release gives the sample back; the decoder's mutex is held.
func (p *mfPicture) release() {
	if p.s == nil && p.tex.t == nil && p.bad == nil {
		return
	}
	d := p.d
	if p.g != nil {
		if d.streak++; !p.read {
			d.streak = 0
		}
	}
	switch {
	case p.held:
		d.unhold(p)
		p.s.release()
	case p.s == nil && p.tex.t == nil:
	case p.tex.t != nil && d.t != nil && len(d.stages) < 64:
		d.stages = append(d.stages, p.tex)
	case p.tex.t != nil:
		p.tex.t.release()
	case p.own.s == nil:
		p.s.release() // the transform's own sample
	case d.t != nil && p.lay == d.lay && len(d.free) < 64:
		d.free = append(d.free, p.own)
	default:
		p.own.release()
	}
	p.s, p.own, p.tex, p.held, p.bad = nil, sample{}, texture{}, false, nil
	delete(d.live, p)
	stats.pictures.Add(-1)
}

// releaseAll releases the pictures that are still out.
func (d *mfVideoDecoder) releaseAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for p := range d.live {
		p.release()
	}
	d.out = d.out[:0]
}

// keep makes p, which is of the sample s the transform has just given, a
// picture decoded on the graphics processor. It keeps the transform's texture
// until it is read, unless pictures are being read one after another: then
// its copy is queued at once, to be made while the picture before is worked
// on. No more than d.hold pictures keep a texture: the oldest is copied
// when another would be one too many.
func (d *mfVideoDecoder) keep(p *mfPicture) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	p.g = d.dev
	if d.hold < 1 || d.streak >= 2 {
		st, err := d.stage(p.g, p.s)
		if err != nil {
			return err
		}
		// The picture is the copy; the sample goes back to the transform
		// with its texture.
		p.s, p.tex = nil, st
		return nil
	}
	for len(d.held) >= d.hold {
		d.held[0].settle()
	}
	p.s.call(slotAddRef)
	p.held = true
	d.held = append(d.held, p)
	return nil
}

// unhold takes p out of the pictures that keep a texture of the transform's;
// the decoder's mutex is held.
func (d *mfVideoDecoder) unhold(p *mfPicture) {
	if i := slices.Index(d.held, p); i >= 0 {
		d.held = slices.Delete(d.held, i, i+1)
	}
}

// settle queues the copy of a picture that keeps the transform's texture
// into a staging texture, and gives the transform its sample back; the
// decoder's mutex is held. A picture that could not be copied says why when
// it is read.
func (p *mfPicture) settle() {
	d := p.d
	d.unhold(p)
	p.tex, p.bad = d.stage(p.g, p.s)
	p.s.release()
	p.s, p.held = nil, false
}

// planes calls use with the picture's two planes, from its first row and
// sample on, and the length of a row in bytes. The planes are valid until use
// returns.
func (p *mfPicture) planes(use func(y, c []byte, stride int)) error {
	p.d.mu.Lock()
	if p.held {
		p.settle()
	}
	s, tex, bad := p.s, p.tex, p.bad
	p.read = true
	p.d.mu.Unlock()
	if bad != nil {
		return bad
	}
	if tex.t != nil {
		return tex.read(p.lay, use)
	}
	if s == nil {
		return errors.New("oscodec: a decoded picture was used after its release")
	}
	l := p.lay
	short := false
	err := read(s, func(b []byte) {
		bytes := 1
		if l.deep {
			bytes = 2
		}
		yAt := l.y*l.stride + l.x*bytes
		cAt := l.rows*l.stride + (l.y/2)*l.stride + (l.x/2)*2*bytes
		if len(b) < l.size || yAt > l.rows*l.stride || cAt > len(b) {
			short = true
			return
		}
		use(b[yAt:l.rows*l.stride], b[cAt:], l.stride)
	})
	if err == nil && short {
		err = errors.New("oscodec: decoded frame has no readable planes")
	}
	return err
}

// Frame copies the bi-planar buffer into a planar frame. A picture of 10
// bits is reduced to 8 by dropping the low bits: the tone mapping of such a
// picture reads it with DeepFrame instead.
func (p *mfPicture) Frame(into *codec.VideoFrame) (*codec.VideoFrame, error) {
	l := p.lay
	w, h := l.w, l.h
	cw, ch := (w+1)/2, (h+1)/2
	var f *codec.VideoFrame
	err := p.planes(func(y, c []byte, stride int) {
		f = into.Reuse(w, h)
		f.Matrix, f.FullRange = l.matrix, l.fullRange
		if l.deep {
			// The upper byte of each sample of 16 bits. This is every picture
			// of a 10-bit stream decoded on the graphics processor, which
			// gives no other format, so it is done without a deep frame
			// between.
			for r := range h {
				from, to := y[r*stride:][:2*w], f.Y[r*w:r*w+w]
				for x := range to {
					to[x] = from[2*x+1]
				}
			}
			for r := range ch {
				from, cb, cr := c[r*stride:][:4*cw], f.Cb[r*cw:r*cw+cw], f.Cr[r*cw:r*cw+cw]
				for x := range cb {
					cb[x], cr[x] = from[4*x+1], from[4*x+3]
				}
			}
			return
		}
		for r := range h {
			copy(f.Y[r*w:r*w+w], y[r*stride:])
		}
		for r := range ch {
			kernels.SplitPairs(f.Cb[r*cw:r*cw+cw], f.Cr[r*cw:r*cw+cw], c[r*stride:])
		}
	})
	return f, err
}

// DeepFrame copies the picture into a planar deep frame. P010 holds each
// sample in the top bits of 16, as a DeepFrame does; a picture of 8 bits,
// which is what a stream of 8 bits gives whatever was asked for, is widened
// by repeating each sample in the low byte.
func (p *mfPicture) DeepFrame(into *codec.DeepFrame) (*codec.DeepFrame, error) {
	if !p.d.cfg.Deep {
		return nil, errors.New("oscodec: the decoder was not opened for pictures of more than 8 bits")
	}
	return p.deepFrame(into)
}

func (p *mfPicture) deepFrame(into *codec.DeepFrame) (*codec.DeepFrame, error) {
	l := p.lay
	w, h := l.w, l.h
	cw, ch := (w+1)/2, (h+1)/2
	var f *codec.DeepFrame
	err := p.planes(func(y, c []byte, stride int) {
		f = into.Reuse(w, h)
		f.Depth, f.Matrix, f.FullRange = 10, l.matrix, l.fullRange
		if !l.deep {
			for r := range h {
				row := y[r*stride:]
				for x := range w {
					f.Y[r*w+x] = uint16(row[x]) * 0x101
				}
			}
			for r := range ch {
				row := c[r*stride:]
				for x := range cw {
					f.Cb[r*cw+x], f.Cr[r*cw+x] = uint16(row[2*x])*0x101, uint16(row[2*x+1])*0x101
				}
			}
			return
		}
		for r := range h {
			copy(f.Y[r*w:r*w+w], unsafe.Slice((*uint16)(unsafe.Pointer(&y[r*stride])), w))
		}
		for r := range ch {
			kernels.SplitPairs16(f.Cb[r*cw:r*cw+cw], f.Cr[r*cw:r*cw+cw],
				unsafe.Slice((*uint16)(unsafe.Pointer(&c[r*stride])), 2*cw))
		}
	})
	return f, err
}

// timeBias keeps the times given to the decoder above zero for packets a
// little before a stream's start.
const timeBias = 1 << 40

// packetTime returns the presentation time of the packet whose sample was
// given the time key, and forgets it. The decoder does not always return
// the time it was given: for a frame coded as two fields it has been seen
// to return one unit less (SPEC §14.1), so the nearest time within a tenth
// of a millisecond is taken for it. A time that is none of those given
// stands for itself.
func (d *mfVideoDecoder) packetTime(key int64) time.Duration {
	const near, old = 1000, 10 * second
	best, found := key, false
	if _, ok := d.times[key]; ok {
		found = true
	} else {
		for k := range d.times {
			if dist := max(k-key, key-k); dist <= near && (!found || dist < max(best-key, key-best)) {
				best, found = k, true
			}
		}
	}
	pts := time.Duration(key-timeBias) * 100
	if found {
		pts = d.times[best]
		delete(d.times, best)
	}
	// Times long past are of samples that gave no picture of their own (the
	// second field of a frame, a sample that could not be decoded).
	if len(d.times) > 256 {
		for k := range d.times {
			if k < key-old {
				delete(d.times, k)
			}
		}
	}
	return pts
}

// collect takes the pictures the decoder has ready.
func (d *mfVideoDecoder) collect() error {
	for range 1 << 16 {
		d.mu.Lock()
		l := d.lay
		if !d.t.provides {
			if n := len(d.free); n > 0 {
				d.t.out, d.free = d.free[n-1], d.free[:n-1]
			}
		}
		d.mu.Unlock()
		if !d.t.provides && d.t.out.s == nil {
			var err error
			if d.t.out, err = newSample(l.size); err != nil {
				return err
			}
		}
		hr, err := d.t.output(func(s *comObject) error {
			p := &mfPicture{d: d, lay: l, s: s}
			switch {
			case d.dev != nil && d.t.provides && isTexture(s):
				if err := d.keep(p); err != nil {
					return err
				}
				stats.graphics.Add(1)
			case d.t.provides:
				s.call(slotAddRef)
			default:
				p.own, d.t.out = d.t.out, sample{}
			}
			var key int64
			s.call(slotGetSampleTime, uintptr(unsafe.Pointer(&key)))
			pts := d.packetTime(key)
			d.mu.Lock()
			d.live[p] = struct{}{}
			d.out = append(d.out, codec.TimedPicture{Picture: p, PTS: pts})
			d.mu.Unlock()
			stats.pictures.Add(1)
			return nil
		})
		switch {
		case err != nil:
			return err
		case hr == hrNeedMoreInput:
			d.mu.Lock()
			if d.t.out.s != nil {
				d.free, d.t.out = append(d.free, d.t.out), sample{}
			}
			d.mu.Unlock()
			return nil
		case hr == hrStreamChange:
			if err := d.negotiate(); err != nil {
				d.dead = err
				return err
			}
		case failed(hr) && d.dev != nil:
			return d.dev.failure("decoding a video frame", hr)
		case failed(hr):
			return mfErr("decoding a video frame", hr)
		}
	}
	return errors.New("oscodec: the video decoder does not come to an end")
}

func (d *mfVideoDecoder) take() []codec.TimedPicture {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.out
	d.out = d.out[:0]
	return out
}

func (d *mfVideoDecoder) fail(err error) ([]codec.TimedPicture, error) {
	d.failed = true
	stats.failures.Add(1)
	return d.take(), err
}

func (d *mfVideoDecoder) Decode(p []byte, pts time.Duration) ([]codec.TimedPicture, error) {
	if d.t == nil {
		return nil, errors.New("oscodec: decoder is closed")
	}
	if len(p) == 0 {
		return nil, nil
	}
	if d.dead != nil {
		return d.fail(d.dead)
	}
	if d.restarted && d.used {
		if cleanStart(d.cfg.Codec, d.lenSize, p) {
			stats.reused.Add(1)
		} else {
			// The decoder still refers to pictures of the stream before.
			d.shut()
			if err := d.open(); err != nil {
				return nil, err
			}
		}
	}
	d.restarted, d.used = false, true
	// The decoder reads a byte stream, with the parameter sets in it.
	var err error
	d.data = append(d.data[:0], d.params...)
	if d.data, err = annexB(d.data, p, d.lenSize); err != nil {
		return d.fail(err)
	}
	d.params = nil
	in, err := newSample(len(d.data))
	if err != nil {
		return nil, err
	}
	defer in.release()
	if err := in.write(d.data); err != nil {
		return nil, err
	}
	key := int64(pts/100) + timeBias
	for {
		if _, taken := d.times[key]; !taken {
			break
		}
		key++
	}
	d.times[key] = pts
	in.setTime(key, 0)
	hr := d.t.input(&in)
	if hr == hrNotAccepting {
		if err := d.collect(); err != nil {
			return d.fail(err)
		}
		hr = d.t.input(&in)
	}
	if failed(hr) {
		delete(d.times, key)
		return d.fail(mfErr("decoding a video frame", hr))
	}
	if err := d.collect(); err != nil {
		return d.fail(err)
	}
	return d.take(), nil
}

// Flush returns the pictures the decoder was holding back to put them in
// order.
func (d *mfVideoDecoder) Flush() ([]codec.TimedPicture, error) {
	if d.t == nil {
		return nil, nil
	}
	if d.dead != nil {
		return d.take(), d.dead
	}
	d.t.message(msgEndOfStream)
	if hr := d.t.message(msgDrain); failed(hr) {
		return d.take(), mfErr("ending the video stream", hr)
	}
	err := d.collect()
	return d.take(), err
}

func (d *mfVideoDecoder) Close() error {
	d.shut()
	d.releaseAll()
	return nil
}

// --- encode ------------------------------------------------------------------

var (
	// Properties of an encoder (codecapi.h).
	encRateControl = guid{0x1c0608e9, 0x370c, 0x4710, [8]byte{0x8a, 0x58, 0xcb, 0x61, 0x81, 0xc4, 0x24, 0x23}}
	encMeanBitRate = guid{0xf7222374, 0x2144, 0x4815, [8]byte{0xb5, 0x50, 0xa3, 0x7f, 0x8e, 0x12, 0xee, 0x52}}
	encMaxBitRate  = guid{0x9651eae4, 0x39b9, 0x4ebf, [8]byte{0x85, 0xef, 0xd7, 0xf4, 0x44, 0xec, 0x74, 0x65}}
	encGOPSize     = guid{0x95f31b26, 0x95a4, 0x41aa, [8]byte{0x93, 0x03, 0x24, 0x6a, 0x7f, 0xc6, 0xee, 0xf1}}
	encBPictures   = guid{0x8d390aac, 0xdc5c, 0x4200, [8]byte{0xb5, 0x7f, 0x81, 0x4d, 0x04, 0xba, 0xba, 0xb2}}
	encQuality     = guid{0xfcbf57a3, 0x7ea5, 0x4b0c, [8]byte{0x96, 0x44, 0x69, 0xb4, 0x0c, 0x39, 0xc3, 0x91}}
)

// variant mirrors a VARIANT that holds an unsigned number of 32 bits.
type variant struct {
	vt    uint16
	_     [3]uint16
	value uint64
	_     uint64
}

type mfVideoEncoder struct {
	t      *transform
	cfg    EncodeConfig
	next   int64
	nv12   []byte
	config []byte
	// given holds the numbers of the frames the encoder has and has not
	// returned. shift is what it adds to the time of every frame: nothing,
	// or with B-frames one frame's length, to keep decode times from being
	// negative. It is read off the first sample, which is frame 0.
	given   map[int64]bool
	shift   int64
	begun   bool
	flushed bool
}

// NewH264Encoder returns a Media Foundation H.264 High profile encoder, the
// one of Windows that runs in software. Frames must be BT.709 limited range
// with even dimensions. Unless c.Reorder is set samples come out in
// presentation order and need no composition offsets.
//
// A Quality runs the encoder in its quality mode, at that fraction of its
// scale of 0 to 100 (CODECAPI_AVEncCommonQuality). Measured on real footage
// the scale is close to VideoToolbox's, so one setting gives about the same
// picture on both (SPEC §14.1). MaxBitrate is ignored in that mode. A
// Bitrate alone is a long-term average that the encoder comes to over
// seconds, starting from its default quality: a clip of a few seconds can
// come out at several times the rate asked for.
func NewH264Encoder(c EncodeConfig) (codec.VideoStreamEncoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	if c.Width <= 0 || c.Height <= 0 || c.Width%2 != 0 || c.Height%2 != 0 || c.Width > 1<<15 || c.Height > 1<<15 {
		return nil, fmt.Errorf("oscodec: H.264 needs even picture dimensions, not %dx%d", c.Width, c.Height)
	}
	if c.FrameNum <= 0 || c.FrameDen <= 0 || c.FrameNum > 1<<30 || c.FrameDen > 1<<30 {
		return nil, fmt.Errorf("oscodec: unsupported frame rate %d/%d", c.FrameNum, c.FrameDen)
	}
	if c.Quality < 0 || c.Quality > 1 {
		return nil, fmt.Errorf("oscodec: encoder quality %v is outside 0..1", c.Quality)
	}
	t, err := newTransform(&clsidH264Encoder)
	if err != nil {
		return nil, err
	}
	e := &mfVideoEncoder{t: t, cfg: c, given: map[int64]bool{}}
	fps := int((c.FrameNum + c.FrameDen/2) / c.FrameDen)
	key := c.KeyInterval
	if key <= 0 {
		key = 2 * max(fps, 1)
	}
	bitrate := min(c.Bitrate, 1<<30)
	if bitrate <= 0 {
		bitrate = 4_000_000
	}
	// Rate control: a quality, or an average bit rate with a ceiling if one
	// was asked for.
	const peakConstrained, unconstrained, quality = 1, 2, 3 // eAVEncCommonRateControlMode
	mode := uint32(unconstrained)
	if c.MaxBitrate > 0 {
		mode = peakConstrained
	}
	if c.Quality > 0 {
		mode = quality
	}
	bframes := uint32(0)
	if c.Reorder {
		bframes = 2
	}
	var api *comObject
	if hr := t.mft.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidCodecAPI)), uintptr(unsafe.Pointer(&api))); failed(hr) {
		e.Close()
		return nil, mfErr("reaching the H.264 encoder's settings", hr)
	}
	defer api.release()
	set := func(what string, key *guid, v uint32) error {
		const ui4 = 19 // VT_UI4
		val := variant{vt: ui4, value: uint64(v)}
		if hr := api.call(slotCodecSetValue, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&val))); failed(hr) {
			return mfErr("setting the encoder's "+what, hr)
		}
		return nil
	}
	err = errors.Join(
		set("rate control", &encRateControl, mode),
		set("bit rate", &encMeanBitRate, uint32(bitrate)),
		set("keyframe interval", &encGOPSize, uint32(key)),
		set("frame reordering", &encBPictures, bframes),
	)
	if err == nil && c.Quality > 0 {
		err = set("quality", &encQuality, uint32(math.Round(c.Quality*100)))
	}
	if err == nil && c.MaxBitrate > 0 {
		err = set("bit rate ceiling", &encMaxBitRate, uint32(min(c.MaxBitrate, 1<<30)))
	}
	if err != nil {
		e.Close()
		return nil, err
	}
	const progressive, high = 2, 100 // MFVideoInterlace_Progressive, eAVEncH264VProfile_High
	size := a64(&mtFrameSize, uint32(c.Width), uint32(c.Height))
	rate := a64(&mtFrameRate, uint32(c.FrameNum), uint32(c.FrameDen))
	out, err := newMediaType(
		aGUID(&mtMajorType, &mediaTypeVideo), aGUID(&mtSubtype, &videoFormatH264),
		a32(&mtAvgBitrate, uint32(bitrate)), size, rate, a32(&mtInterlaceMode, progressive),
		a32(&mtMPEG2Profile, high), a64(&mtPixelAspect, 1, 1))
	if err != nil {
		e.Close()
		return nil, err
	}
	if hr := t.setOutput(out); failed(hr) {
		e.Close()
		return nil, mfErr(fmt.Sprintf("opening the H.264 encoder for %dx%d", c.Width, c.Height), hr)
	}
	const bt709, limited = 1, 2 // MFVideoTransferMatrix_BT709, MFNominalRange_16_235
	in, err := newMediaType(
		aGUID(&mtMajorType, &mediaTypeVideo), aGUID(&mtSubtype, &videoFormatNV12),
		size, rate, a32(&mtInterlaceMode, progressive), a64(&mtPixelAspect, 1, 1),
		a32(&mtYUVMatrix, bt709), a32(&mtNominalRange, limited))
	if err != nil {
		e.Close()
		return nil, err
	}
	if hr := t.setInput(in); failed(hr) {
		e.Close()
		return nil, mfErr("giving the H.264 encoder its input format", hr)
	}
	if err := t.prepare(c.Width*c.Height*3/2 + 4096); err != nil {
		e.Close()
		return nil, err
	}
	t.message(msgBeginStream)
	t.message(msgStartOfStream)
	return e, nil
}

// mulDiv is a*b/c to the nearest whole number, for numbers that are not
// negative, without the product having to fit in 64 bits.
func mulDiv(a, b, c int64) int64 {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	lo, carry := bits.Add64(lo, uint64(c)/2, 0)
	hi += carry
	if hi >= uint64(c) {
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, uint64(c))
	return int64(min(q, math.MaxInt64))
}

// second is a second in the units of a sample's time, 100 ns.
const second = 10_000_000

// frameTime is when frame n starts, in units of 100 ns.
func (e *mfVideoEncoder) frameTime(n int64) int64 {
	return mulDiv(n, second*e.cfg.FrameDen, e.cfg.FrameNum)
}

// samples takes what the encoder has ready. It writes a byte stream with
// the parameter sets in it; a sample of a file has neither start codes nor
// parameter sets, which are kept for the configuration record.
func (e *mfVideoEncoder) samples() (out []codec.EncodedFrame, err error) {
	for range 1 << 16 {
		hr, err := e.t.output(func(s *comObject) error {
			var at int64
			s.call(slotGetSampleTime, uintptr(unsafe.Pointer(&at)))
			if !e.begun {
				e.begun, e.shift = true, at
			}
			n := mulDiv(max(at-e.shift, 0), e.cfg.FrameNum, second*e.cfg.FrameDen)
			if !e.given[n] {
				return errors.New("oscodec: the H.264 encoder returned a sample that is no frame it was given")
			}
			delete(e.given, n)
			fr := codec.EncodedFrame{Index: n}
			var sps, pps [][]byte
			err := read(s, func(b []byte) {
				codechdr.SplitAnnexB(b, func(nal []byte) {
					switch nal[0] & 0x1f {
					case 7:
						sps = append(sps, append([]byte(nil), nal...))
						return
					case 8:
						pps = append(pps, append([]byte(nil), nal...))
						return
					case 9: // access unit delimiter: of no use in a file
						return
					case 5:
						fr.Sync = true
					}
					fr.Data = append(fr.Data, byte(len(nal)>>24), byte(len(nal)>>16), byte(len(nal)>>8), byte(len(nal)))
					fr.Data = append(fr.Data, nal...)
				})
			})
			if err != nil {
				return err
			}
			if e.config == nil {
				if e.config, err = codechdr.AVCRecord(sps, pps); err != nil {
					return err
				}
			}
			if len(fr.Data) > 0 {
				out = append(out, fr)
			}
			return nil
		})
		switch {
		case err != nil:
			return out, err
		case hr == hrNeedMoreInput:
			return out, nil
		case hr == hrStreamChange:
			// The output type gained the parameter sets; it is still the
			// one that was set.
			mt, err := e.t.chooseOutput(func(*comObject) bool { return true })
			if err != nil {
				return out, err
			}
			mt.release()
		case failed(hr):
			return out, mfErr("encoding a video frame", hr)
		}
	}
	return out, errors.New("oscodec: the H.264 encoder does not come to an end")
}

func (e *mfVideoEncoder) Encode(f *codec.VideoFrame) ([]codec.EncodedFrame, error) {
	if e.t == nil || e.flushed {
		return nil, errors.New("oscodec: encoder is closed")
	}
	w, h := e.cfg.Width, e.cfg.Height
	if f.Width != w || f.Height != h {
		return nil, fmt.Errorf("oscodec: frame is %dx%d, encoder expects %dx%d", f.Width, f.Height, w, h)
	}
	// NV12: the luma plane, then the chroma planes interleaved.
	cw, ch := w/2, h/2
	if cap(e.nv12) < w*h+2*cw*ch {
		e.nv12 = make([]byte, w*h+2*cw*ch)
	}
	b := e.nv12[:w*h+2*cw*ch]
	for y := range h {
		copy(b[y*w:y*w+w], f.Y[y*f.YStride:])
	}
	for y := range ch {
		cb, cr := f.Cb[y*f.CStride:y*f.CStride+cw], f.Cr[y*f.CStride:y*f.CStride+cw]
		row := b[w*h+y*w : w*h+y*w+2*cw]
		for x := range cw {
			row[2*x], row[2*x+1] = cb[x], cr[x]
		}
	}
	in, err := newSample(len(b))
	if err != nil {
		return nil, err
	}
	defer in.release()
	if err := in.write(b); err != nil {
		return nil, err
	}
	at := e.frameTime(e.next)
	in.setTime(at, max(e.frameTime(e.next+1)-at, 1))
	e.given[e.next] = true
	e.next++
	var out []codec.EncodedFrame
	hr := e.t.input(&in)
	if hr == hrNotAccepting {
		if out, err = e.samples(); err != nil {
			return out, err
		}
		hr = e.t.input(&in)
	}
	if failed(hr) {
		return out, mfErr("encoding a video frame", hr)
	}
	more, err := e.samples()
	return append(out, more...), err
}

func (e *mfVideoEncoder) Flush() ([]codec.EncodedFrame, error) {
	if e.t == nil || e.flushed {
		return nil, nil
	}
	e.flushed = true
	e.t.message(msgEndOfStream)
	if hr := e.t.message(msgDrain); failed(hr) {
		return nil, mfErr("ending the video stream", hr)
	}
	return e.samples()
}

func (e *mfVideoEncoder) Config() []byte { return e.config }

func (e *mfVideoEncoder) Close() error {
	if e.t != nil {
		e.t.close()
		e.t = nil
	}
	return nil
}

// PairsFields reports what the H.264 decoder does with a frame whose two
// fields come in two samples (field pictures out of a transport stream). The
// decoder of Windows returns one frame for the two, the fields woven, under
// the time of the first sample; VideoToolbox returns a picture for each
// sample, the field stretched to a frame.
const PairsFields = true

var (
	hevcOnce sync.Once
	hevcHere bool
)

// Has reports whether the system has a decoder for the codec named: "h264"
// and "aac" wherever Media Foundation is, and "hevc" only where the HEVC
// Video Extensions are installed, which they are not on every machine.
func Has(name string) bool {
	if Load() != nil {
		return false
	}
	switch name {
	case "h264", "aac":
		return true
	case "hevc":
		hevcOnce.Do(func() {
			if t, err := findTransform(&categoryVideoDecoder, &mediaTypeVideo, &videoFormatHEVC); err == nil {
				t.close()
				hevcHere = true
			}
		})
		return hevcHere
	}
	return false
}
