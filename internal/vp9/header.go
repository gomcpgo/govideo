package vp9

import "errors"

// uncompressedHeader reads the header every frame starts with (section
// 6.2). For a frame that only asks for an earlier frame to be shown again
// it returns that frame.
func (d *Decoder) uncompressedHeader(r *bitReader) (*Frame, error) {
	if r.f(2) != 2 {
		return nil, errors.New("vp9: not a VP9 frame")
	}
	profile := r.bit()
	profile |= r.bit() << 1
	if profile != 0 {
		return nil, &ErrProfile{profile}
	}
	if r.flag() { // show_existing_frame
		f := d.store[r.f(3)]
		if f == nil || r.over {
			return nil, ErrNoKeyFrame
		}
		return f, nil
	}
	h := &d.hdr
	h.key = !r.flag()
	h.show = r.flag()
	h.errorRes = r.flag()
	h.intraOnly, h.resetContext = false, 0
	if h.key {
		if err := syncCode(r); err != nil {
			return nil, err
		}
		// The colour space, of which 7 is RGB and not for this profile,
		// and the range of the samples.
		if r.f(3) == 7 {
			return nil, errors.New("vp9: RGB in a profile that has none")
		}
		d.fullRange = r.flag()
		h.refreshFlags = 0xff
		h.intra = true
		if err := d.frameSize(r.f(16)+1, r.f(16)+1); err != nil {
			return nil, err
		}
		renderSize(r)
	} else {
		if !h.show {
			h.intraOnly = r.flag()
		}
		h.intra = h.intraOnly
		if !h.errorRes {
			h.resetContext = r.f(2)
		}
		if h.intraOnly {
			if err := syncCode(r); err != nil {
				return nil, err
			}
			h.refreshFlags = r.f(8)
			if err := d.frameSize(r.f(16)+1, r.f(16)+1); err != nil {
				return nil, err
			}
			renderSize(r)
		} else {
			h.refreshFlags = r.f(8)
			for i := range h.refIdx {
				h.refIdx[i] = r.f(3)
				h.signBias[lastFrame+i] = r.flag()
				if d.store[h.refIdx[i]] == nil {
					return nil, ErrNoKeyFrame
				}
			}
			// The size of one of the reference frames, or a new one.
			w, hh := 0, 0
			for i := range h.refIdx {
				if r.flag() {
					w, hh = d.store[h.refIdx[i]].Width, d.store[h.refIdx[i]].Height
					break
				}
			}
			if w == 0 {
				w, hh = r.f(16)+1, r.f(16)+1
			}
			if err := d.frameSize(w, hh); err != nil {
				return nil, err
			}
			renderSize(r)
			// A reference frame may be of another size, within limits,
			// and one of the three must be within them (section 7.2.5).
			ok := false
			for i := range h.refIdx {
				f := d.store[h.refIdx[i]]
				ok = ok || 2*w >= f.Width && 2*hh >= f.Height && w <= 16*f.Width && hh <= 16*f.Height
			}
			if !ok {
				return nil, errors.New("vp9: no reference frame of a size the frame can use")
			}
			h.highPrecision = r.flag()
			h.filter = filterSwitchable
			if !r.flag() {
				h.filter = [4]int{filterSmooth, filterRegular, filterSharp, filterBilinear}[r.f(2)]
			}
		}
	}
	h.refreshContext, h.parallel = false, true
	if !h.errorRes {
		h.refreshContext = r.flag()
		h.parallel = r.flag()
	}
	h.contextIdx = r.f(2)
	if h.intra || h.errorRes {
		// The frame does not depend on what frames before it left behind.
		d.seg.on, d.seg.data, d.seg.abs = [8][4]bool{}, [8][4]int{}, false
		clear(d.prevSeg)
		d.lf.deltaEnabled = true
		d.lf.refDeltas, d.lf.modeDeltas = [4]int{1, 0, -1, -1}, [2]int{}
		h.signBias = [4]bool{}
		d.probs = defaultProbabilities()
		if h.key || h.errorRes || h.resetContext == 3 {
			for i := range d.contexts {
				d.contexts[i], d.saved[i] = d.probs, true
			}
		} else if h.resetContext == 2 {
			d.contexts[h.contextIdx], d.saved[h.contextIdx] = d.probs, true
		}
		h.contextIdx = 0
	}

	// The loop filter (section 6.2.8). A delta that is not sent keeps its
	// value.
	d.lf.level = r.f(6)
	d.lf.sharpness = r.f(3)
	d.lf.deltaEnabled = r.flag()
	if d.lf.deltaEnabled && r.flag() {
		for i := range d.lf.refDeltas {
			if r.flag() {
				d.lf.refDeltas[i] = r.s(6)
			}
		}
		for i := range d.lf.modeDeltas {
			if r.flag() {
				d.lf.modeDeltas[i] = r.s(6)
			}
		}
	}

	// Quantizers (section 6.2.9).
	delta := func() int {
		if r.flag() {
			return r.s(4)
		}
		return 0
	}
	h.baseQ = r.f(8)
	h.yDC, h.uvDC, h.uvAC = delta(), delta(), delta()
	h.lossless = h.baseQ == 0 && h.yDC == 0 && h.uvDC == 0 && h.uvAC == 0

	// Segments (section 6.2.11): up to eight kinds of block, each with a
	// quantizer, a filter level, a reference frame and a flag for blocks
	// that are copied as they are.
	prob := func() uint8 {
		if r.flag() {
			return uint8(r.f(8))
		}
		return 255
	}
	s := &d.seg
	s.enabled = r.flag()
	s.updateMap, s.temporal = false, false
	if s.enabled {
		s.updateMap = r.flag()
		if s.updateMap {
			for i := range s.treeProbs {
				s.treeProbs[i] = prob()
			}
			s.temporal = r.flag()
			for i := range s.predProbs {
				s.predProbs[i] = 255
				if s.temporal {
					s.predProbs[i] = prob()
				}
			}
		}
		if r.flag() {
			s.abs = r.flag()
			for i := range s.data {
				for j, bits := range [4]int{8, 6, 2, 0} {
					v := 0
					s.on[i][j] = r.flag()
					if s.on[i][j] {
						v = r.f(bits)
						if j < segRef && r.flag() {
							v = -v
						}
					}
					s.data[i][j] = v
				}
			}
		}
	}

	// Tiles (section 6.2.13): the picture in columns, at least 256 samples
	// wide and at most 4096, that are coded apart, and in up to four rows.
	sb := (h.miCols + 7) >> 3
	lo, hi := 0, 1
	for 64<<lo < sb {
		lo++
	}
	for sb>>hi >= 4 {
		hi++
	}
	h.tileColsLog2 = lo
	for h.tileColsLog2 < hi-1 && r.flag() {
		h.tileColsLog2++
	}
	h.tileRowsLog2 = r.bit()
	if h.tileRowsLog2 == 1 {
		h.tileRowsLog2 += r.bit()
	}
	if r.over {
		return nil, errShort
	}
	return nil, nil
}

func syncCode(r *bitReader) error {
	if r.f(8) != 0x49 || r.f(8) != 0x83 || r.f(8) != 0x42 {
		return errors.New("vp9: no sync code in a frame that starts a sequence")
	}
	return nil
}

// renderSize reads the size the picture is meant to be shown at, which
// decoding takes no notice of.
func renderSize(r *bitReader) {
	if r.flag() {
		r.f(32)
	}
}

// frameSize sets the size of the frame, and what follows from it (sections
// 6.2.6 and 7.2.6).
func (d *Decoder) frameSize(w, h int) error {
	cols, rows := (w+7)>>3, (h+7)>>3
	if cols*rows*64 > maxSamples {
		return errors.New("vp9: picture too large")
	}
	same := d.sized && w == d.lastW && h == d.lastH
	if !same {
		d.prevSeg = make([]uint8, cols*rows)
	}
	d.usePrevMvs = same && d.lastShow && !d.errorRes && !d.intra && len(d.prevMi) == cols*rows
	d.width, d.height, d.miCols, d.miRows = w, h, cols, rows
	d.sized, d.lastW, d.lastH, d.lastShow = true, w, h, d.show
	return nil
}

// compressedHeader reads the second header (section 6.3): how transform
// sizes are chosen, and changes to the probabilities.
func (d *Decoder) compressedHeader(data []byte) error {
	b := &boolDecoder{}
	if err := b.init(data); err != nil {
		return err
	}
	p := &d.probs
	d.txMode = 0
	if !d.lossless {
		d.txMode = b.literal(2)
		if d.txMode == 3 {
			d.txMode += b.literal(1)
		}
	}
	if d.txMode == txSelect {
		for size := 1; size <= 3; size++ {
			for i := range p.tx[size] {
				for j := 0; j < size; j++ {
					diffUpdate(b, &p.tx[size][i][j])
				}
			}
		}
	}
	for size := 0; size <= int(txModeToBiggestTxSize[d.txMode]); size++ {
		if b.literal(1) == 0 {
			continue
		}
		for i := range p.coef[size] {
			for j := range p.coef[size][i] {
				for k := range p.coef[size][i][j] {
					for l := range p.coef[size][i][j][k] {
						if k == 0 && l >= 3 {
							break
						}
						for m := range p.coef[size][i][j][k][l] {
							diffUpdate(b, &p.coef[size][i][j][k][l][m])
						}
					}
				}
			}
		}
	}
	for i := range p.skip {
		diffUpdate(b, &p.skip[i])
	}
	if d.intra {
		return nil
	}
	for i := range p.interMode {
		for j := range p.interMode[i] {
			diffUpdate(b, &p.interMode[i][j])
		}
	}
	if d.filter == filterSwitchable {
		for i := range p.interpFilter {
			for j := range p.interpFilter[i] {
				diffUpdate(b, &p.interpFilter[i][j])
			}
		}
	}
	for i := range p.isInter {
		diffUpdate(b, &p.isInter[i])
	}

	// Whether blocks are predicted from one frame, from two, or say which
	// (section 6.3.12). Two are possible only when the three reference
	// frames do not all lie on the same side in time; the frame that lies
	// alone is then one of the two of every pair.
	d.refMode = 0
	if d.signBias[goldenFrame] != d.signBias[lastFrame] || d.signBias[altrefFrame] != d.signBias[lastFrame] {
		if b.literal(1) == 1 {
			d.refMode = 1 + b.literal(1)
			switch {
			case d.signBias[lastFrame] == d.signBias[goldenFrame]:
				d.compFixed, d.compVar = altrefFrame, [2]uint8{lastFrame, goldenFrame}
			case d.signBias[lastFrame] == d.signBias[altrefFrame]:
				d.compFixed, d.compVar = goldenFrame, [2]uint8{lastFrame, altrefFrame}
			default:
				d.compFixed, d.compVar = lastFrame, [2]uint8{goldenFrame, altrefFrame}
			}
		}
	}
	if d.refMode == 2 {
		for i := range p.compMode {
			diffUpdate(b, &p.compMode[i])
		}
	}
	if d.refMode != 1 {
		for i := range p.singleRef {
			diffUpdate(b, &p.singleRef[i][0])
			diffUpdate(b, &p.singleRef[i][1])
		}
	}
	if d.refMode != 0 {
		for i := range p.compRef {
			diffUpdate(b, &p.compRef[i])
		}
	}
	for i := range p.yMode {
		for j := range p.yMode[i] {
			diffUpdate(b, &p.yMode[i][j])
		}
	}
	for i := range p.partition {
		for j := range p.partition[i] {
			diffUpdate(b, &p.partition[i][j])
		}
	}

	for j := range p.mvJoint {
		mvUpdate(b, &p.mvJoint[j])
	}
	for i := 0; i < 2; i++ {
		mvUpdate(b, &p.mvSign[i])
		for j := range p.mvClass[i] {
			mvUpdate(b, &p.mvClass[i][j])
		}
		mvUpdate(b, &p.mvClass0Bit[i])
		for j := range p.mvBits[i] {
			mvUpdate(b, &p.mvBits[i][j])
		}
	}
	for i := 0; i < 2; i++ {
		for j := range p.mvClass0Fr[i] {
			for k := range p.mvClass0Fr[i][j] {
				mvUpdate(b, &p.mvClass0Fr[i][j][k])
			}
		}
		for k := range p.mvFr[i] {
			mvUpdate(b, &p.mvFr[i][k])
		}
	}
	if d.highPrecision {
		for i := 0; i < 2; i++ {
			mvUpdate(b, &p.mvClass0Hp[i])
			mvUpdate(b, &p.mvHp[i])
		}
	}
	return nil
}

// diffUpdate reads a change to a probability, if there is one: a
// difference coded so that small ones are short (sections 6.3.3 to 6.3.6).
func diffUpdate(b *boolDecoder, p *uint8) {
	if b.bool(252) == 0 {
		return
	}
	var delta int
	switch {
	case b.literal(1) == 0:
		delta = b.literal(4)
	case b.literal(1) == 0:
		delta = b.literal(4) + 16
	case b.literal(1) == 0:
		delta = b.literal(5) + 32
	default:
		delta = b.literal(7)
		if delta < 65 {
			delta += 64
		} else {
			delta = delta<<1 - 1 + b.literal(1)
		}
	}
	if delta >= len(invMapTable) {
		return // not a difference the format has
	}
	recenter := func(v, m int) int {
		switch {
		case v > 2*m:
			return v
		case v&1 == 1:
			return m - (v+1)>>1
		}
		return m + v>>1
	}
	v, m := int(invMapTable[delta]), int(*p)-1
	if m<<1 <= 255 {
		*p = uint8(1 + recenter(v, m))
	} else {
		*p = uint8(255 - recenter(v, 254-m))
	}
}

func mvUpdate(b *boolDecoder, p *uint8) {
	if b.bool(252) == 1 {
		*p = uint8(b.literal(7)<<1 | 1)
	}
}
