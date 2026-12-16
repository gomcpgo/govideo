package vp9

// block is what has been read of the block being decoded (sections 6.4.4
// to 6.4.20).
type block struct {
	miRow, miCol   int
	miSize         uint8
	availU, availL bool
	segment        uint8
	skip           bool
	isInter        bool
	txSize         uint8
	uvTxSize       uint8 // of the chroma
	yMode, uvMode  uint8
	subModes       [4]uint8
	ref            [2]uint8
	interp         uint8        // the filter between samples
	mvs            [2][4]motion // by reference frame of the pair and by quarter of the block

	// The neighbours' reference frames, for the contexts of this block's.
	leftRef, aboveRef       [2]uint8
	leftIntra, aboveIntra   bool
	leftSingle, aboveSingle bool

	// Motion vector prediction (section 6.5).
	refList      [2]motion
	refCount     int
	modeContext  [4]uint8
	nearest      [2]motion
	near         [2]motion
	best         [2]motion
	eobTotal     int
	tokens       [1024]int32
	tokenCache   [1024]uint8
	txType       int
	left, above  *miInfo // the blocks to the left and above, or nil
	intermediate [(64 + 7) * 64]byte
	second       [64 * 64]byte
}

// modeInfo reads how the block is predicted (section 6.4.5).
func (d *tileDecoder) modeInfo() {
	b := &d.block
	b.left, b.above = nil, nil
	if b.availL {
		b.left = &d.mi[b.miRow*d.miCols+b.miCol-1]
	}
	if b.availU {
		b.above = &d.mi[(b.miRow-1)*d.miCols+b.miCol]
	}
	if d.intra {
		d.intraFrameModeInfo()
	} else {
		d.interFrameModeInfo()
	}
}

// intraFrameModeInfo reads a block of a frame that is predicted from
// itself alone (section 6.4.6): its modes are coded by those of the blocks
// above and to the left.
func (d *tileDecoder) intraFrameModeInfo() {
	b, bd := &d.block, &d.bd
	b.segment = 0
	if d.seg.enabled && d.seg.updateMap {
		b.segment = uint8(bd.tree(segmentTree[:], d.seg.treeProbs[:]))
	}
	d.readSkip()
	d.readTxSize(true)
	b.ref, b.isInter = [2]uint8{}, false
	mode := func(above, left uint8) uint8 {
		return uint8(bd.tree(intraModeTree[:], kfYModeProbs[above][left][:]))
	}
	if b.miSize >= block8x8 {
		above, left := uint8(dcPred), uint8(dcPred)
		if b.above != nil {
			above = b.above.subModes[2]
		}
		if b.left != nil {
			left = b.left.subModes[1]
		}
		b.yMode = mode(above, left)
		b.subModes = [4]uint8{b.yMode, b.yMode, b.yMode, b.yMode}
	} else {
		w, h := int(num4x4BlocksWideLookup[b.miSize]), int(num4x4BlocksHighLookup[b.miSize])
		for idy := 0; idy < 2; idy += h {
			for idx := 0; idx < 2; idx += w {
				above, left := uint8(dcPred), uint8(dcPred)
				if idy > 0 {
					above = b.subModes[idx]
				} else if b.above != nil {
					above = b.above.subModes[2+idx]
				}
				if idx > 0 {
					left = b.subModes[idy*2]
				} else if b.left != nil {
					left = b.left.subModes[1+idy*2]
				}
				m := mode(above, left)
				for y := 0; y < h; y++ {
					for x := 0; x < w; x++ {
						b.subModes[(idy+y)*2+idx+x] = m
					}
				}
				b.yMode = m
			}
		}
	}
	b.uvMode = uint8(bd.tree(intraModeTree[:], kfUVModeProbs[b.yMode][:]))
}

// segFeature reports whether the block's segment has the feature on.
func (d *tileDecoder) segFeature(feature int) bool {
	return d.seg.enabled && d.seg.on[d.block.segment][feature]
}

// readSkip reads whether the block has no coefficients (section 6.4.8).
func (d *tileDecoder) readSkip() {
	b := &d.block
	if d.segFeature(segSkip) {
		b.skip = true
		return
	}
	ctx := 0
	if b.above != nil && b.above.skip {
		ctx++
	}
	if b.left != nil && b.left.skip {
		ctx++
	}
	v := d.bd.bool(d.probs.skip[ctx])
	d.counts.skip[ctx][v]++
	b.skip = v == 1
}

// readTxSize reads the size of the block's transforms, or takes the largest
// the frame and the block allow (section 6.4.10).
func (d *tileDecoder) readTxSize(allowSelect bool) {
	b := &d.block
	most := maxTxSizeLookup[b.miSize]
	if !allowSelect || d.txMode != txSelect || b.miSize < block8x8 {
		b.txSize = min(most, txModeToBiggestTxSize[d.txMode])
		return
	}
	above, left := most, most
	if b.above != nil && !b.above.skip {
		above = b.above.txSize
	}
	if b.left != nil && !b.left.skip {
		left = b.left.txSize
	}
	if b.left == nil {
		left = above
	}
	if b.above == nil {
		above = left
	}
	ctx := 0
	if above+left > most {
		ctx = 1
	}
	tree := txSize8Tree[:]
	switch most {
	case 3:
		tree = txSize32Tree[:]
	case 2:
		tree = txSize16Tree[:]
	}
	b.txSize = uint8(d.bd.tree(tree, d.probs.tx[most][ctx][:]))
	d.counts.txSize[most][ctx][b.txSize]++
}

// interFrameModeInfo reads a block of a frame that may be predicted from
// other frames (section 6.4.11).
func (d *tileDecoder) interFrameModeInfo() {
	b, bd := &d.block, &d.bd
	b.leftRef, b.aboveRef = [2]uint8{}, [2]uint8{}
	if b.left != nil {
		b.leftRef = b.left.ref
	}
	if b.above != nil {
		b.aboveRef = b.above.ref
	}
	b.leftIntra, b.aboveIntra = b.leftRef[0] == intraFrame, b.aboveRef[0] == intraFrame
	b.leftSingle, b.aboveSingle = b.leftRef[1] == 0, b.aboveRef[1] == 0

	// The segment (section 6.4.12): read, or the one the map of the frame
	// before has here, which is the smallest it has under the block.
	b.segment = 0
	if d.seg.enabled {
		bw, bh := int(num8x8BlocksWideLookup[b.miSize]), int(num8x8BlocksHighLookup[b.miSize])
		predicted := uint8(7)
		for y := 0; y < min(bh, d.miRows-b.miRow); y++ {
			for x := 0; x < min(bw, d.miCols-b.miCol); x++ {
				predicted = min(predicted, d.prevSeg[(b.miRow+y)*d.miCols+b.miCol+x])
			}
		}
		switch {
		case !d.seg.updateMap:
			b.segment = predicted
		case !d.seg.temporal:
			b.segment = uint8(bd.tree(segmentTree[:], d.seg.treeProbs[:]))
		default:
			ctx := d.leftSegPred[b.miRow] + d.aboveSegPred[b.miCol]
			flag := uint8(bd.bool(d.seg.predProbs[ctx]))
			if flag == 1 {
				b.segment = predicted
			} else {
				b.segment = uint8(bd.tree(segmentTree[:], d.seg.treeProbs[:]))
			}
			for i := 0; i < bw; i++ {
				d.aboveSegPred[b.miCol+i] = flag
			}
			for i := 0; i < bh; i++ {
				d.leftSegPred[b.miRow+i] = flag
			}
		}
	}
	d.readSkip()

	// Whether the block is predicted from another frame (section 6.4.13).
	if d.segFeature(segRef) {
		b.isInter = d.seg.data[b.segment][segRef] != intraFrame
	} else {
		ctx := 0
		switch {
		case b.availU && b.availL:
			if b.leftIntra && b.aboveIntra {
				ctx = 3
			} else if b.leftIntra || b.aboveIntra {
				ctx = 1
			}
		case b.availU && b.aboveIntra, b.availL && b.leftIntra:
			ctx = 2
		}
		v := bd.bool(d.probs.isInter[ctx])
		d.counts.isInter[ctx][v]++
		b.isInter = v == 1
	}
	d.readTxSize(!b.skip || !b.isInter)
	if b.isInter {
		d.interBlockModeInfo()
		return
	}

	// A block predicted within the frame (section 6.4.15).
	b.ref = [2]uint8{}
	mode := func(ctx uint8) uint8 {
		m := uint8(bd.tree(intraModeTree[:], d.probs.yMode[ctx][:]))
		d.counts.intraMode[ctx][m]++
		return m
	}
	if b.miSize >= block8x8 {
		b.yMode = mode(sizeGroupLookup[b.miSize])
		b.subModes = [4]uint8{b.yMode, b.yMode, b.yMode, b.yMode}
	} else {
		w, h := int(num4x4BlocksWideLookup[b.miSize]), int(num4x4BlocksHighLookup[b.miSize])
		for idy := 0; idy < 2; idy += h {
			for idx := 0; idx < 2; idx += w {
				m := mode(0)
				for y := 0; y < h; y++ {
					for x := 0; x < w; x++ {
						b.subModes[(idy+y)*2+idx+x] = m
					}
				}
				b.yMode = m
			}
		}
	}
	b.uvMode = uint8(bd.tree(intraModeTree[:], d.probs.uvMode[b.yMode][:]))
	d.counts.uvMode[b.yMode][b.uvMode]++
}

// interBlockModeInfo reads the reference frames, the filter and the motion
// vectors of a block predicted from other frames (section 6.4.16).
func (d *tileDecoder) interBlockModeInfo() {
	b, bd := &d.block, &d.bd
	d.readRefFrames()
	compound := 0
	if b.ref[1] > intraFrame {
		compound = 1
	}
	for j := 0; j <= compound; j++ {
		d.findMvRefs(b.ref[j], -1)
		d.findBestRefMvs(j)
	}
	interMode := func() uint8 {
		ctx := b.modeContext[b.ref[0]]
		m := bd.tree(interModeTree[:], d.probs.interMode[ctx][:])
		d.counts.interMode[ctx][m]++
		return uint8(nearestMV + m)
	}
	if d.segFeature(segSkip) {
		b.yMode = zeroMV
	} else if b.miSize >= block8x8 {
		b.yMode = interMode()
	}

	b.interp = uint8(d.filter)
	if d.filter == filterSwitchable {
		// The context is the filter of the neighbours, where they have
		// one and agree.
		left, above := uint8(3), uint8(3)
		if b.left != nil && b.leftRef[0] > intraFrame {
			left = b.left.interp
		}
		if b.above != nil && b.aboveRef[0] > intraFrame {
			above = b.above.interp
		}
		ctx := uint8(3)
		switch {
		case left == above:
			ctx = left
		case left == 3:
			ctx = above
		case above == 3:
			ctx = left
		}
		b.interp = uint8(bd.tree(interpFilterTree[:], d.probs.interpFilter[ctx][:]))
		d.counts.interpFilter[ctx][b.interp]++
	}

	b.mvs[1] = [4]motion{}
	if b.miSize >= block8x8 {
		mv := d.assignMv(compound)
		for j := 0; j <= compound; j++ {
			b.mvs[j] = [4]motion{mv[j], mv[j], mv[j], mv[j]}
		}
		return
	}
	// A block smaller than 8 by 8 has a mode and vectors for each part.
	w, h := int(num4x4BlocksWideLookup[b.miSize]), int(num4x4BlocksHighLookup[b.miSize])
	for idy := 0; idy < 2; idy += h {
		for idx := 0; idx < 2; idx += w {
			b.yMode = interMode()
			if b.yMode == nearestMV || b.yMode == nearMV {
				for j := 0; j <= compound; j++ {
					d.appendSub8x8Mvs(idy*2+idx, j)
				}
			}
			mv := d.assignMv(compound)
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					for j := 0; j <= compound; j++ {
						b.mvs[j][(idy+y)*2+idx+x] = mv[j]
					}
				}
			}
		}
	}
}

// readRefFrames reads which frame or pair of frames the block is predicted
// from (section 6.4.17). The contexts are those of section 9.3.2: what the
// blocks above and to the left are predicted from.
func (d *tileDecoder) readRefFrames() {
	b, bd := &d.block, &d.bd
	if d.segFeature(segRef) {
		b.ref = [2]uint8{uint8(d.seg.data[b.segment][segRef]), 0}
		return
	}
	bit := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	fixed, varRef := d.compFixed, d.compVar
	compound := d.refMode == 1
	if d.refMode == 2 {
		ctx := 1
		switch {
		case b.availU && b.availL:
			switch {
			case b.aboveSingle && b.leftSingle:
				ctx = bit(b.aboveRef[0] == fixed) ^ bit(b.leftRef[0] == fixed)
			case b.aboveSingle:
				ctx = 2 + bit(b.aboveRef[0] == fixed || b.aboveIntra)
			case b.leftSingle:
				ctx = 2 + bit(b.leftRef[0] == fixed || b.leftIntra)
			default:
				ctx = 4
			}
		case b.availU:
			ctx = 3
			if b.aboveSingle {
				ctx = bit(b.aboveRef[0] == fixed)
			}
		case b.availL:
			ctx = 3
			if b.leftSingle {
				ctx = bit(b.leftRef[0] == fixed)
			}
		}
		v := bd.bool(d.probs.compMode[ctx])
		d.counts.compMode[ctx][v]++
		compound = v == 1
	}

	if compound {
		fix := bit(d.signBias[fixed])
		vary := 1 - fix
		ctx := 2
		switch {
		case b.availU && b.availL:
			switch {
			case b.aboveIntra && b.leftIntra:
				ctx = 2
			case b.leftIntra:
				if b.aboveSingle {
					ctx = 1 + 2*bit(b.aboveRef[0] != varRef[1])
				} else {
					ctx = 1 + 2*bit(b.aboveRef[vary] != varRef[1])
				}
			case b.aboveIntra:
				if b.leftSingle {
					ctx = 1 + 2*bit(b.leftRef[0] != varRef[1])
				} else {
					ctx = 1 + 2*bit(b.leftRef[vary] != varRef[1])
				}
			default:
				vrfa, vrfl := b.aboveRef[vary], b.leftRef[vary]
				if b.aboveSingle {
					vrfa = b.aboveRef[0]
				}
				if b.leftSingle {
					vrfl = b.leftRef[0]
				}
				switch {
				case vrfa == vrfl && varRef[1] == vrfa:
					ctx = 0
				case b.leftSingle && b.aboveSingle:
					switch {
					case vrfa == fixed && vrfl == varRef[0], vrfl == fixed && vrfa == varRef[0]:
						ctx = 4
					case vrfa == vrfl:
						ctx = 3
					default:
						ctx = 1
					}
				case b.leftSingle || b.aboveSingle:
					vrfc, rfs := vrfl, vrfa
					if b.leftSingle {
						vrfc = vrfa
					}
					if !b.aboveSingle {
						rfs = vrfl
					}
					switch {
					case vrfc == varRef[1] && rfs != varRef[1]:
						ctx = 1
					case rfs == varRef[1] && vrfc != varRef[1]:
						ctx = 2
					default:
						ctx = 4
					}
				case vrfa == vrfl:
					ctx = 4
				default:
					ctx = 2
				}
			}
		case b.availU:
			switch {
			case b.aboveIntra:
				ctx = 2
			case b.aboveSingle:
				ctx = 3 * bit(b.aboveRef[0] != varRef[1])
			default:
				ctx = 4 * bit(b.aboveRef[vary] != varRef[1])
			}
		case b.availL:
			switch {
			case b.leftIntra:
				ctx = 2
			case b.leftSingle:
				ctx = 3 * bit(b.leftRef[0] != varRef[1])
			default:
				ctx = 4 * bit(b.leftRef[vary] != varRef[1])
			}
		}
		v := bd.bool(d.probs.compRef[ctx])
		d.counts.compRef[ctx][v]++
		b.ref[fix] = fixed
		b.ref[vary] = varRef[v]
		return
	}

	// One frame: the last frame or one of the others, then which of them.
	has := func(ref [2]uint8, f uint8) bool { return ref[0] == f || ref[1] == f }
	ctx := 2
	switch {
	case b.availU && b.availL:
		switch {
		case b.aboveIntra && b.leftIntra:
			ctx = 2
		case b.leftIntra:
			if b.aboveSingle {
				ctx = 4 * bit(b.aboveRef[0] == lastFrame)
			} else {
				ctx = 1 + bit(has(b.aboveRef, lastFrame))
			}
		case b.aboveIntra:
			if b.leftSingle {
				ctx = 4 * bit(b.leftRef[0] == lastFrame)
			} else {
				ctx = 1 + bit(has(b.leftRef, lastFrame))
			}
		case b.aboveSingle && b.leftSingle:
			ctx = 2*bit(b.aboveRef[0] == lastFrame) + 2*bit(b.leftRef[0] == lastFrame)
		case !b.aboveSingle && !b.leftSingle:
			ctx = 1 + bit(has(b.aboveRef, lastFrame) || has(b.leftRef, lastFrame))
		default:
			rfs, crf := b.aboveRef[0], b.leftRef
			if !b.aboveSingle {
				rfs, crf = b.leftRef[0], b.aboveRef
			}
			if rfs == lastFrame {
				ctx = 3 + bit(has(crf, lastFrame))
			} else {
				ctx = bit(has(crf, lastFrame))
			}
		}
	case b.availU:
		switch {
		case b.aboveIntra:
			ctx = 2
		case b.aboveSingle:
			ctx = 4 * bit(b.aboveRef[0] == lastFrame)
		default:
			ctx = 1 + bit(has(b.aboveRef, lastFrame))
		}
	case b.availL:
		switch {
		case b.leftIntra:
			ctx = 2
		case b.leftSingle:
			ctx = 4 * bit(b.leftRef[0] == lastFrame)
		default:
			ctx = 1 + bit(has(b.leftRef, lastFrame))
		}
	}
	v := bd.bool(d.probs.singleRef[ctx][0])
	d.counts.singleRef[ctx][0][v]++
	b.ref = [2]uint8{lastFrame, 0}
	if v == 0 {
		return
	}

	ctx = 2
	switch {
	case b.availU && b.availL:
		switch {
		case b.aboveIntra && b.leftIntra:
			ctx = 2
		case b.leftIntra:
			switch {
			case !b.aboveSingle:
				ctx = 1 + 2*bit(has(b.aboveRef, goldenFrame))
			case b.aboveRef[0] == lastFrame:
				ctx = 3
			default:
				ctx = 4 * bit(b.aboveRef[0] == goldenFrame)
			}
		case b.aboveIntra:
			switch {
			case !b.leftSingle:
				ctx = 1 + 2*bit(has(b.leftRef, goldenFrame))
			case b.leftRef[0] == lastFrame:
				ctx = 3
			default:
				ctx = 4 * bit(b.leftRef[0] == goldenFrame)
			}
		case b.aboveSingle && b.leftSingle:
			switch {
			case b.aboveRef[0] == lastFrame && b.leftRef[0] == lastFrame:
				ctx = 3
			case b.aboveRef[0] == lastFrame:
				ctx = 4 * bit(b.leftRef[0] == goldenFrame)
			case b.leftRef[0] == lastFrame:
				ctx = 4 * bit(b.aboveRef[0] == goldenFrame)
			default:
				ctx = 2*bit(b.aboveRef[0] == goldenFrame) + 2*bit(b.leftRef[0] == goldenFrame)
			}
		case !b.aboveSingle && !b.leftSingle:
			if b.aboveRef == b.leftRef {
				ctx = 3 * bit(has(b.aboveRef, goldenFrame))
			} else {
				ctx = 2
			}
		default:
			rfs, crf := b.aboveRef[0], b.leftRef
			if !b.aboveSingle {
				rfs, crf = b.leftRef[0], b.aboveRef
			}
			switch rfs {
			case goldenFrame:
				ctx = 3 + bit(has(crf, goldenFrame))
			case altrefFrame:
				ctx = bit(has(crf, goldenFrame))
			default:
				ctx = 1 + 2*bit(has(crf, goldenFrame))
			}
		}
	case b.availU:
		switch {
		case b.aboveIntra || b.aboveRef[0] == lastFrame && b.aboveSingle:
			ctx = 2
		case b.aboveSingle:
			ctx = 4 * bit(b.aboveRef[0] == goldenFrame)
		default:
			ctx = 3 * bit(has(b.aboveRef, goldenFrame))
		}
	case b.availL:
		switch {
		case b.leftIntra || b.leftRef[0] == lastFrame && b.leftSingle:
			ctx = 2
		case b.leftSingle:
			ctx = 4 * bit(b.leftRef[0] == goldenFrame)
		default:
			ctx = 3 * bit(has(b.leftRef, goldenFrame))
		}
	}
	v = bd.bool(d.probs.singleRef[ctx][1])
	d.counts.singleRef[ctx][1][v]++
	b.ref[0] = uint8(goldenFrame + v)
}

// assignMv returns the vectors of the block, or of a part of it, for its
// mode: one read from the stream as a difference from the best predicted
// vector, one of the two predicted vectors, or none (section 6.4.18).
func (d *tileDecoder) assignMv(compound int) (mv [2]motion) {
	b := &d.block
	for i := 0; i <= compound; i++ {
		switch b.yMode {
		case newMV:
			mv[i] = d.readMv(i)
		case nearestMV:
			mv[i] = b.nearest[i]
		case nearMV:
			mv[i] = b.near[i]
		}
	}
	return mv
}

// readMv reads a motion vector as its difference from the best predicted
// one (sections 6.4.19 and 6.4.20), in eighths of a sample. The last bit of
// each component is only read where vectors are that fine and the
// predicted one is small.
func (d *tileDecoder) readMv(ref int) motion {
	b, bd, p, c := &d.block, &d.bd, &d.probs, &d.counts
	best := b.best[ref]
	fine := d.highPrecision && usesFine(best)
	component := func(comp int) int16 {
		sign := bd.bool(p.mvSign[comp])
		c.mvSign[comp][sign]++
		class := bd.tree(mvClassTree[:], p.mvClass[comp][:])
		c.mvClass[comp][class]++
		var mag int
		if class == 0 {
			first := bd.bool(p.mvClass0Bit[comp])
			c.mvClass0Bit[comp][first]++
			fr := bd.tree(mvFrTree[:], p.mvClass0Fr[comp][first][:])
			c.mvClass0Fr[comp][first][fr]++
			hp := 1
			if fine {
				hp = bd.bool(p.mvClass0Hp[comp])
			}
			c.mvClass0Hp[comp][hp]++
			mag = (first<<3 | fr<<1 | hp) + 1
		} else {
			whole := 0
			for i := 0; i < class; i++ {
				v := bd.bool(p.mvBits[comp][i])
				c.mvBits[comp][i][v]++
				whole |= v << i
			}
			mag = 2 << (class + 2)
			fr := bd.tree(mvFrTree[:], p.mvFr[comp][:])
			c.mvFr[comp][fr]++
			hp := 1
			if fine {
				hp = bd.bool(p.mvHp[comp])
			}
			c.mvHp[comp][hp]++
			mag += (whole<<3 | fr<<1 | hp) + 1
		}
		if sign == 1 {
			mag = -mag
		}
		return int16(mag)
	}
	joint := bd.tree(mvJointTree[:], p.mvJoint[:])
	c.mvJoint[joint]++
	mv := best
	if joint >= 2 {
		mv.row += component(0)
	}
	if joint&1 == 1 {
		mv.col += component(1)
	}
	return mv
}
