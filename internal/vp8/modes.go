package vp8

// modes reads how macroblock mb is predicted (RFC 6386 sections 10, 11 and
// 16), from the first partition. left, above and corner are its neighbours,
// which are all zero where the frame ends.
func (d *Decoder) modes(b *boolDecoder, mb, left, above, corner *mbInfo, row, col int) {
	if d.seg.updateMap {
		if b.bool(d.seg.treeProbs[0]) == 1 {
			mb.segment = uint8(2 + b.bool(d.seg.treeProbs[2]))
		} else {
			mb.segment = uint8(b.bool(d.seg.treeProbs[1]))
		}
	} else if d.key {
		mb.segment = 0
	}
	// In a frame without these flags no macroblock is skipped, as section
	// 9.11 says and as ffmpeg's decoder does; the reference decoder goes
	// by the flag the macroblock had in the frame before
	// (TestStreamsAgainstFFmpeg).
	mb.skip = d.skipEnabled && b.bool(d.probSkip) == 1

	if !d.key && b.bool(d.probIntra) == 1 {
		d.inter(b, mb, left, above, corner, row, col)
		return
	}
	mb.ref, mb.mv = refIntra, motion{}
	if d.key {
		// In a key frame the mode of each part is coded by the modes of
		// the parts above it and left of it.
		mb.yMode = uint8(b.tree(keyYModeTree[:], keyYModeProbs[:]))
		if mb.yMode == predB {
			for i := range mb.modes {
				a, l := mb.modes[(i-4)&15], mb.modes[(i-1)&15]
				if i < 4 {
					a = partMode(above, i+12)
				}
				if i&3 == 0 {
					l = partMode(left, i+3)
				}
				mb.modes[i] = uint8(b.tree(bModeTree[:], keyBModeProbs[a][l][:]))
			}
		}
		mb.uvMode = uint8(b.tree(uvModeTree[:], keyUVModeProbs[:]))
		return
	}
	mb.yMode = uint8(b.tree(yModeTree[:], d.probs.yMode[:]))
	if mb.yMode == predB {
		for i := range mb.modes {
			mb.modes[i] = uint8(b.tree(bModeTree[:], defaultBModeProbs[:]))
		}
	}
	mb.uvMode = uint8(b.tree(uvModeTree[:], d.probs.uvMode[:]))
}

// partMode returns the mode of part i of a neighbour, for the coding of
// the part next to it: a block predicted whole counts as parts of the mode
// most like its own.
func partMode(mb *mbInfo, i int) uint8 {
	switch mb.yMode {
	case predB:
		return mb.modes[i]
	case predV:
		return bVE
	case predH:
		return bHE
	case predTM:
		return bTM
	}
	return bDC
}

// inter reads the reference frame and the motion vectors of a macroblock
// predicted from another frame (RFC 6386 section 16.3).
func (d *Decoder) inter(b *boolDecoder, mb, left, above, corner *mbInfo, row, col int) {
	mb.ref = refLast
	if b.bool(d.probLast) == 1 {
		mb.ref = uint8(refGolden + b.bool(d.probGolden))
	}

	// The vectors of the three neighbours decoded before this one, the
	// most used first, and how much each is used: near[0] and cnt[0] are
	// for the zero vector, and near[0] becomes the best of them, from
	// which a new vector is coded.
	var near [4]motion
	var cnt [4]int
	n := 0
	if above.ref != refIntra {
		if above.mv != (motion{}) {
			n++
			near[n] = d.biased(above, mb)
		}
		cnt[n] += 2
	}
	if left.ref != refIntra {
		if left.mv != (motion{}) {
			if v := d.biased(left, mb); v != near[n] {
				n++
				near[n] = v
			}
			cnt[n] += 2
		} else {
			cnt[0] += 2
		}
	}
	if corner.ref != refIntra {
		if corner.mv != (motion{}) {
			if v := d.biased(corner, mb); v != near[n] {
				n++
				near[n] = v
			}
			cnt[n]++
		} else {
			cnt[0]++
		}
	}
	if cnt[3] > 0 && near[n] == near[1] {
		cnt[1]++
	}
	cnt[3] = 0
	if above.yMode == mvSplit {
		cnt[3] += 2
	}
	if left.yMode == mvSplit {
		cnt[3] += 2
	}
	if corner.yMode == mvSplit {
		cnt[3]++
	}
	if cnt[2] > cnt[1] {
		cnt[1], cnt[2] = cnt[2], cnt[1]
		near[1], near[2] = near[2], near[1]
	}
	if cnt[1] >= cnt[0] {
		near[0] = near[1]
	}

	var p [4]uint8
	for i := range p {
		p[i] = mvCountsToProbs[cnt[i]][i]
	}
	mb.yMode = uint8(b.tree(mvRefTree[:], p[:]))
	mb.uvMode = mb.yMode

	// A vector taken from the neighbours may point at most a macroblock
	// and a little past the frame, in eighths of a sample.
	clamp := func(v motion) motion {
		x := min(max(int(v.x), -(col+1)<<7), (d.mbw-col)<<7)
		y := min(max(int(v.y), -(row+1)<<7), (d.mbh-row)<<7)
		return motion{int16(x), int16(y)}
	}
	switch mb.yMode {
	case mvNearest:
		mb.mv = clamp(near[1])
	case mvNear:
		mb.mv = clamp(near[2])
	case mvZero:
		mb.mv = motion{}
	case mvNew:
		mb.mv = d.vector(b, clamp(near[0]))
	case mvSplit:
		d.split(b, mb, left, above, clamp(near[0]))
		mb.mv = mb.mvs[15]
	}
}

// biased returns the vector of neighbour nb as macroblock mb sees it:
// turned round when the two refer to frames on opposite sides in time.
func (d *Decoder) biased(nb, mb *mbInfo) motion {
	v := nb.mv
	if d.signBias[nb.ref] != d.signBias[mb.ref] {
		v.x, v.y = -v.x, -v.y
	}
	return v
}

// split reads the vectors of a macroblock whose parts move apart (RFC 6386
// section 16.4): how it is divided, and a vector for each division, which
// is that of the part to the left or above, zero, or a new one.
func (d *Decoder) split(b *boolDecoder, mb, left, above *mbInfo, best motion) {
	id := b.tree(splitMVTree[:], splitMVProbs[:])
	part := &mvPartitions[id]
	count := [4]int{2, 2, 4, 16}[id]
	for j := 0; j < count; j++ {
		k := 0
		for int(part[k]) != j {
			k++
		}
		var l, a motion
		switch {
		case k&3 != 0:
			l = mb.mvs[k-1]
		case left.yMode == mvSplit:
			l = left.mvs[k+3]
		default:
			l = left.mv
		}
		switch {
		case k >= 4:
			a = mb.mvs[k-4]
		case above.yMode == mvSplit:
			a = above.mvs[k+12]
		default:
			a = above.mv
		}
		ctx := 0
		switch {
		case l == a && l == (motion{}):
			ctx = 4
		case l == a:
			ctx = 3
		case a == (motion{}):
			ctx = 2
		case l == (motion{}):
			ctx = 1
		}
		var v motion
		switch b.tree(subMVRefTree[:], subMVRefProbs[ctx][:]) {
		case subLeft:
			v = l
		case subAbove:
			v = a
		case subNew:
			v = d.vector(b, best)
		}
		for ; k < 16; k++ {
			if int(part[k]) == j {
				mb.mvs[k] = v
			}
		}
	}
}

// vector reads a motion vector as its difference from base, the row first
// (RFC 6386 section 17).
func (d *Decoder) vector(b *boolDecoder, base motion) motion {
	y := mvComponent(b, &d.probs.mv[0])
	x := mvComponent(b, &d.probs.mv[1])
	return motion{base.x + x, base.y + y}
}

// mvComponent reads one component of a vector, in quarters of a sample,
// and returns it in eighths. p holds the probabilities of: a long form, the
// sign, the 7 nodes of the tree of the short values, and the 10 bits of a
// long value.
func mvComponent(b *boolDecoder, p *[19]uint8) int16 {
	const short, long = 2, 9
	x := 0
	if b.bool(p[0]) == 1 {
		for i := 0; i < 3; i++ {
			x += b.bool(p[long+i]) << i
		}
		for i := 9; i > 3; i-- {
			x += b.bool(p[long+i]) << i
		}
		// A long value is 8 or more, so its bit 3 is only sent when a
		// higher bit is set.
		if x&0xfff0 == 0 || b.bool(p[long+3]) == 1 {
			x += 8
		}
	} else {
		x = b.tree(smallMVTree[:], p[short:short+7])
	}
	if x != 0 && b.bool(p[1]) == 1 {
		x = -x
	}
	return int16(x << 1)
}
