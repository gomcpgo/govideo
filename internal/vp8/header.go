package vp8

// header reads the frame header from the first partition (RFC 6386 section
// 9, in the order of section 19.2) and sets up the partitions of
// coefficients, which are the data after the first partition.
func (d *Decoder) header(b *boolDecoder, rest []byte) error {
	if d.key {
		// A bit for the colour space, of which there is one, and a bit that
		// says the samples need no clamping, which is done all the same.
		// (The reference decoder refuses a frame that sets either.)
		b.literal(2)
		d.seg.enabled, d.seg.abs = false, false
		d.seg.quant, d.seg.level = [4]int{}, [4]int{}
		d.lf.refDelta, d.lf.modeDelta = [4]int{}, [4]int{}
	}

	// Segments: up to four kinds of macroblock with a quantizer and a
	// filter level each. What a frame does not state is kept.
	d.seg.enabled = b.flag()
	d.seg.updateMap = false
	if d.seg.enabled {
		d.seg.updateMap = b.flag()
		if b.flag() {
			d.seg.abs = b.flag()
			for i := range d.seg.quant {
				d.seg.quant[i] = b.optional(7)
			}
			for i := range d.seg.level {
				d.seg.level[i] = b.optional(6)
			}
		}
		if d.seg.updateMap {
			for i := range d.seg.treeProbs {
				d.seg.treeProbs[i] = 255
				if b.flag() {
					d.seg.treeProbs[i] = uint8(b.literal(8))
				}
			}
		}
	}

	// The loop filter. A delta that is not sent keeps its value, as
	// section 9.4 says and as ffmpeg's decoder does; the reference decoder
	// sets it to zero. The test vectors pass either way, and so do the
	// recordings tried: TestStreamsAgainstFFmpeg has a stream that tells.
	d.lf.simple = b.flag()
	d.lf.level = b.literal(6)
	d.lf.sharpness = b.literal(3)
	d.lf.deltas = b.flag()
	if d.lf.deltas && b.flag() {
		for i := range d.lf.refDelta {
			if b.flag() {
				d.lf.refDelta[i] = b.signed(6)
			}
		}
		for i := range d.lf.modeDelta {
			if b.flag() {
				d.lf.modeDelta[i] = b.signed(6)
			}
		}
	}

	// The partitions of coefficients: the sizes of all but the last, three
	// bytes each, then the partitions.
	d.nparts = 1 << b.literal(2)
	sizes := 3 * (d.nparts - 1)
	if len(rest) < sizes {
		return errShort
	}
	data := rest[sizes:]
	for i := 0; i < d.nparts; i++ {
		n := len(data)
		if i < d.nparts-1 {
			n = int(rest[3*i]) | int(rest[3*i+1])<<8 | int(rest[3*i+2])<<16
			if n > len(data) {
				return errShort
			}
		}
		d.parts[i].init(data[:n])
		data = data[n:]
	}

	// Quantizers: an index for the luma AC coefficients and five
	// differences from it.
	q := b.literal(7)
	y1dc, y2dc, y2ac, uvdc, uvac := b.optional(4), b.optional(4), b.optional(4), b.optional(4), b.optional(4)
	for s := range d.dequant {
		qs := q
		if d.seg.enabled {
			if d.seg.abs {
				qs = d.seg.quant[s]
			} else {
				qs += d.seg.quant[s]
			}
		}
		f := &d.dequant[s]
		f[0] = [2]int32{quantizer(&dcQ, qs+y1dc), quantizer(&acQ, qs)}
		f[1] = [2]int32{min(quantizer(&dcQ, qs+uvdc), 132), quantizer(&acQ, qs+uvac)}
		f[2] = [2]int32{quantizer(&dcQ, qs+y2dc) * 2, max(quantizer(&acQ, qs+y2ac)*155/100, 8)}
	}

	// Which reference frames this frame becomes or replaces.
	d.refreshGolden, d.refreshAlt, d.refreshLast = true, true, true
	d.copyGolden, d.copyAlt = 0, 0
	d.signBias = [4]bool{}
	if !d.key {
		d.refreshGolden = b.flag()
		d.refreshAlt = b.flag()
		if !d.refreshGolden {
			d.copyGolden = b.literal(2)
		}
		if !d.refreshAlt {
			d.copyAlt = b.literal(2)
		}
		d.signBias[refGolden] = b.flag()
		d.signBias[refAlt] = b.flag()
	}
	d.refreshEntropy = b.flag()
	if !d.key {
		d.refreshLast = b.flag()
	}

	// Probabilities: a key frame starts from the defaults, and a frame
	// that does not refresh them leaves them as they were before it.
	if d.key {
		d.probs = probabilities{coeff: defaultCoeffProbs, mv: defaultMVProbs, yMode: defaultYModeProbs, uvMode: defaultUVModeProbs}
	}
	if !d.refreshEntropy {
		d.saved = d.probs
	}
	for i := range d.probs.coeff {
		for j := range d.probs.coeff[i] {
			for k := range d.probs.coeff[i][j] {
				for l := range d.probs.coeff[i][j][k] {
					if b.bool(coeffUpdateProbs[i][j][k][l]) == 1 {
						d.probs.coeff[i][j][k][l] = uint8(b.literal(8))
					}
				}
			}
		}
	}
	d.skipEnabled = b.flag()
	if d.skipEnabled {
		d.probSkip = uint8(b.literal(8))
	}
	if d.key {
		return nil
	}
	d.probIntra = uint8(b.literal(8))
	d.probLast = uint8(b.literal(8))
	d.probGolden = uint8(b.literal(8))
	if b.flag() {
		for i := range d.probs.yMode {
			d.probs.yMode[i] = uint8(b.literal(8))
		}
	}
	if b.flag() {
		for i := range d.probs.uvMode {
			d.probs.uvMode[i] = uint8(b.literal(8))
		}
	}
	for i := range d.probs.mv {
		for j := range d.probs.mv[i] {
			if b.bool(mvUpdateProbs[i][j]) == 1 {
				// Seven bits: the probability is even, and 1 in place of 0.
				d.probs.mv[i][j] = uint8(max(b.literal(7)<<1, 1))
			}
		}
	}
	return nil
}

// quantizer reads a quantizer table at an index held to its range.
func quantizer(t *[128]int16, i int) int32 {
	return int32(t[min(max(i, 0), 127)])
}
