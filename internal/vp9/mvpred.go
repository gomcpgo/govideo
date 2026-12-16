package vp9

// Motion vector prediction (section 6.5): a block's vectors are coded as
// one of two candidates found among the blocks around it and in the frame
// before, or as a difference from the first of them.

// usesFine reports whether a vector is small enough for vectors coded from
// it to have their last bit (eighths of a sample).
func usesFine(v motion) bool {
	return abs(int(v.row))>>3 < 8 && abs(int(v.col))>>3 < 8
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// clampMv holds a vector to the frame and an edge of border eighths of a
// sample around it, for a block at the place and of the size of the one
// being decoded.
func (d *tileDecoder) clampMv(v motion, border int) motion {
	b := &d.block
	bh, bw := int(num8x8BlocksHighLookup[b.miSize]), int(num8x8BlocksWideLookup[b.miSize])
	top, bottom := -b.miRow*64, (d.miRows-bh-b.miRow)*64
	left, right := -b.miCol*64, (d.miCols-bw-b.miCol)*64
	return motion{
		int16(min(max(int(v.row), top-border), bottom+border)),
		int16(min(max(int(v.col), left-border), right+border)),
	}
}

// addRef adds a candidate to the list of two, unless it is there.
func (b *block) addRef(v motion) {
	if b.refCount >= 2 || b.refCount == 1 && v == b.refList[0] {
		return
	}
	b.refList[b.refCount] = v
	b.refCount++
}

// findMvRefs makes the list of the two candidate vectors for a block, or
// for part of it (part 0 to 3; -1 for the whole), that refers to ref
// (section 6.5.1): the vectors of the blocks around that refer to the same
// frame, then that of the block at this place in the frame before, then
// vectors that refer to other frames, turned round where that frame lies on
// the other side in time. It also sets the context for the block's mode,
// from the modes of the two nearest blocks.
func (d *tileDecoder) findMvRefs(ref uint8, part int) {
	b := &d.block
	b.refCount, b.refList = 0, [2]motion{}
	search := &mvRefBlocks[b.miSize]
	around := [8]*miInfo{}
	counter := 0
	found := false
	for i := range search {
		r, c := b.miRow+int(search[i][0]), b.miCol+int(search[i][1])
		if r < 0 || r >= d.miRows || c < d.miColStart || c >= d.miColEnd {
			continue
		}
		found = true
		cand := &d.mi[r*d.miCols+c]
		around[i] = cand
		if i >= 2 {
			continue
		}
		// The two nearest: of a block in parts, the part that touches.
		counter += int(mode2Counter[cand.yMode])
		for j := 0; j < 2; j++ {
			if cand.ref[j] == ref {
				idx := 3
				if part >= 0 {
					idx = int(idxNColumnToSubblock[part][0])
					if search[i][1] == 0 {
						idx = int(idxNColumnToSubblock[part][1])
					}
				}
				b.addRef(cand.subMvs[j][idx])
				break
			}
		}
	}
	same := func(cand *miInfo) {
		for j := 0; j < 2; j++ {
			if cand.ref[j] == ref {
				b.addRef(cand.mv[j])
				return
			}
		}
	}
	other := func(cand *miInfo) {
		if cand.ref[0] > intraFrame && cand.ref[0] != ref {
			b.addRef(d.towards(cand.mv[0], cand.ref[0], ref))
		}
		if cand.ref[1] > intraFrame && cand.ref[1] != ref && cand.mv[0] != cand.mv[1] {
			b.addRef(d.towards(cand.mv[1], cand.ref[1], ref))
		}
	}
	for _, cand := range around[2:] {
		if cand != nil {
			same(cand)
		}
	}
	var before *miInfo
	if d.usePrevMvs {
		before = &d.prevMi[b.miRow*d.miCols+b.miCol]
		same(before)
	}
	if found {
		for _, cand := range around {
			if cand != nil {
				other(cand)
			}
		}
	}
	if before != nil {
		other(before)
	}
	b.modeContext[ref] = counterToContext[counter]
	for i := range b.refList {
		b.refList[i] = d.clampMv(b.refList[i], 128)
	}
}

// towards returns a vector that refers to frame from as one that refers to
// frame to: turned round when the two lie on opposite sides in time.
func (d *tileDecoder) towards(v motion, from, to uint8) motion {
	if d.signBias[from] != d.signBias[to] {
		return motion{-v.row, -v.col}
	}
	return v
}

// findBestRefMvs makes the candidates the vectors of a whole block: without
// their last bit where the block's vectors have none, and held near the
// frame (section 6.5.12).
func (d *tileDecoder) findBestRefMvs(list int) {
	b := &d.block
	for i := range b.refList {
		v := b.refList[i]
		if !d.highPrecision || !usesFine(v) {
			if v.row&1 != 0 {
				if v.row > 0 {
					v.row--
				} else {
					v.row++
				}
			}
			if v.col&1 != 0 {
				if v.col > 0 {
					v.col--
				} else {
					v.col++
				}
			}
		}
		b.refList[i] = d.clampMv(v, (160-4)<<3)
	}
	b.nearest[list], b.near[list], b.best[list] = b.refList[0], b.refList[1], b.refList[0]
}

// appendSub8x8Mvs makes the two candidates for one part of a block smaller
// than 8 by 8: the vectors of the parts before it come first (section
// 6.5.14).
func (d *tileDecoder) appendSub8x8Mvs(part, list int) {
	b := &d.block
	d.findMvRefs(b.ref[list], part)
	var out [2]motion
	n := 0
	add := func(v motion) {
		if n < 2 && (n == 0 || v != out[0]) {
			out[n] = v
			n++
		}
	}
	mvs := &b.mvs[list]
	switch part {
	case 0:
		out, n = b.refList, 2
	case 1, 2:
		add(mvs[0])
	default:
		add(mvs[2])
		add(mvs[1])
		add(mvs[0])
	}
	add(b.refList[0])
	add(b.refList[1])
	// What is left is the zero vector, which out holds already.
	b.nearest[list], b.near[list] = out[0], out[1]
}
