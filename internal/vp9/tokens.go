package vp9

// The large coefficients: the smallest of each kind, and how many more
// bits say which of the kind it is (section 6.4.26). The kinds are tokens
// 5 to 10.
var (
	extraBase  = [6]int32{5, 7, 11, 19, 35, 67}
	extraCount = [6]int{1, 2, 3, 4, 5, 14}
)

// residual makes the samples of the block: the prediction and, for each
// transform block that lies in the frame, its coefficients transformed
// back (section 6.4.21).
func (d *tileDecoder) residual() {
	b := &d.block
	size := max(b.miSize, block8x8)
	b.uvTxSize = 0
	if b.miSize >= block8x8 {
		b.uvTxSize = min(b.txSize, maxTxSizeLookup[ssSizeLookup[b.miSize][1][1]])
	}
	for plane := 0; plane < 3; plane++ {
		ss, txSize := 0, b.txSize
		if plane > 0 {
			ss, txSize = 1, b.uvTxSize
		}
		step := 1 << txSize
		planeSize := ssSizeLookup[size][ss][ss]
		w4, h4 := int(num4x4BlocksWideLookup[planeSize]), int(num4x4BlocksHighLookup[planeSize])
		baseX, baseY := b.miCol*8>>ss, b.miRow*8>>ss
		if b.isInter {
			if b.miSize < block8x8 {
				for y := 0; y < h4; y++ {
					for x := 0; x < w4; x++ {
						d.predictInter(plane, baseX+4*x, baseY+4*y, 4, 4, y*w4+x)
					}
				}
			} else {
				d.predictInter(plane, baseX, baseY, w4*4, h4*4, 0)
			}
		}
		maxX, maxY := d.miCols*8>>ss, d.miRows*8>>ss
		above, left := d.aboveNonzero[plane], d.leftNonzero[plane]
		part := 0
		for y := 0; y < h4; y += step {
			for x := 0; x < w4; x += step {
				startX, startY := baseX+4*x, baseY+4*y
				nonzero := uint8(0)
				if startX < maxX && startY < maxY {
					if !b.isInter {
						d.predictIntra(plane, startX, startY, b.availL || x > 0, b.availU || y > 0, x+step < w4, txSize, part)
					}
					if !b.skip {
						// The context of the first coefficient: whether
						// the blocks above and to the left, as far as
						// they lie in the frame, had any.
						a, l := uint8(0), uint8(0)
						for i := 0; i < step; i++ {
							if startX>>2+i < d.miCols*2>>ss {
								a |= above[startX>>2+i]
							}
							if startY>>2+i < d.miRows*2>>ss {
								l |= left[startY>>2+i]
							}
						}
						if eob := d.tokens(plane, txSize, part, int(a+l)); eob > 0 {
							nonzero = 1
							b.eobTotal++
							d.reconstruct(plane, startX, startY, txSize, eob)
						}
					}
				}
				for i := 0; i < step; i++ {
					above[startX>>2+i] = nonzero
					left[startY>>2+i] = nonzero
				}
				part++
			}
		}
	}
}

// tokens reads the coefficients of one transform block into the block's
// tokens, in the order of its scan, and returns how many places of the
// scan were read (section 6.4.24). ctx is the context of the first one.
func (d *tileDecoder) tokens(plane int, txSize uint8, part, ctx int) int {
	b, bd := &d.block, &d.bd
	n := 4 << txSize
	clear(b.tokens[:n*n])

	// The transform and the order of the coefficients go by the mode of
	// prediction (section 6.4.25).
	b.txType = dctDCT
	if plane == 0 && txSize < 3 && !d.lossless {
		switch {
		case txSize > 0:
			b.txType = int(mode2TxfmMap[b.yMode])
		case !b.isInter && b.miSize < block8x8:
			b.txType = int(mode2TxfmMap[b.subModes[part]])
		case !b.isInter:
			b.txType = int(mode2TxfmMap[b.yMode])
		}
	}
	var scan []uint16
	band := coefband8x8plus[:]
	switch txSize {
	case 0:
		band = coefband4x4[:]
		scan = [4][]uint16{defaultScan4x4[:], rowScan4x4[:], colScan4x4[:], defaultScan4x4[:]}[b.txType]
	case 1:
		scan = [4][]uint16{defaultScan8x8[:], rowScan8x8[:], colScan8x8[:], defaultScan8x8[:]}[b.txType]
	case 2:
		scan = [4][]uint16{defaultScan16x16[:], rowScan16x16[:], colScan16x16[:], defaultScan16x16[:]}[b.txType]
	default:
		scan = defaultScan32x32[:]
	}

	ref, kind := 0, 0
	if b.isInter {
		ref = 1
	}
	if plane > 0 {
		kind = 1
	}
	probs := &d.probs.coef[txSize][kind][ref]
	seen, ends := &d.counts.token[txSize][kind][ref], &d.counts.moreCoefs[txSize][kind][ref]
	cache := &b.tokenCache
	checkEnd := true
	c := 0
	for ; c < n*n; c++ {
		pos := int(scan[c])
		if c > 0 {
			// The context: the sizes of the coefficients above and to
			// the left of this one in the block, or of the one of them
			// the transform makes the nearer (section 9.3.2).
			i, j := pos/n, pos%n
			up, back := pos-n, pos-1
			switch {
			case i > 0 && j > 0:
				if b.txType == dctADST {
					back = up
				} else if b.txType == adstDCT {
					up = back
				}
			case i > 0:
				back = up
			default:
				up = back
			}
			ctx = int(1+cache[up]+cache[back]) >> 1
		}
		k := band[c]
		p := &probs[k][ctx]
		if checkEnd {
			more := bd.bool(p[0])
			ends[k][ctx][more]++
			if more == 0 {
				break
			}
		}
		if bd.bool(p[1]) == 0 {
			seen[k][ctx][0]++
			cache[pos] = 0
			checkEnd = false
			continue
		}
		checkEnd = true
		var v int32
		if bd.bool(p[2]) == 0 {
			seen[k][ctx][1]++
			cache[pos] = 1
			v = 1
		} else {
			seen[k][ctx][2]++
			// The rest of the token is read with probabilities that
			// follow from the last one read with (section 9.3.2).
			x := (p[2] - 1) / 2
			pareto := &paretoTable[x]
			if p[2]&1 == 0 {
				var mean [8]uint8
				for i := range mean {
					mean[i] = uint8((int(paretoTable[x][i]) + int(paretoTable[x+1][i])) >> 1)
				}
				pareto = &mean
			}
			// The tree from its third node on, the two before it having
			// been read above.
			token := 4
			for token > 0 {
				token = int(tokenTree[token+bd.bool(pareto[token>>1-2])])
			}
			token = -token
			cache[pos] = energyClass[token]
			if token < 5 {
				v = int32(token)
			} else {
				kind := token - 5
				for e := 0; e < extraCount[kind]; e++ {
					v = v<<1 | int32(bd.bool(catProbs[kind+1][e]))
				}
				v += extraBase[kind]
			}
		}
		if bd.bool(128) == 1 {
			v = -v
		}
		b.tokens[pos] = v
	}
	return c
}
