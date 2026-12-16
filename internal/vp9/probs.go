package vp9

import "unsafe"

// probabilities are the tables the syntax elements are read with. A stream
// keeps four sets of them, the frame contexts, and a frame starts from one
// (section 7.2).
type probabilities struct {
	coef         [4][2][2][6][6][3]uint8 // by transform size, plane kind, prediction kind, band, context
	skip         [3]uint8
	tx           [4][2][3]uint8 // by the largest transform size the block allows
	interMode    [7][3]uint8
	interpFilter [4][2]uint8
	isInter      [4]uint8
	compMode     [5]uint8
	singleRef    [5][2]uint8
	compRef      [5]uint8
	yMode        [4][9]uint8
	uvMode       [10][9]uint8
	partition    [16][3]uint8
	mvJoint      [3]uint8
	mvSign       [2]uint8
	mvClass      [2][10]uint8
	mvClass0Bit  [2]uint8
	mvBits       [2][10]uint8
	mvClass0Fr   [2][2][3]uint8
	mvFr         [2][3]uint8
	mvClass0Hp   [2]uint8
	mvHp         [2]uint8
}

// defaultProbabilities are the tables of section 10.5.
func defaultProbabilities() probabilities {
	return probabilities{
		coef: defaultCoefProbs, skip: defaultSkipProb, tx: defaultTxProbs, interMode: defaultInterModeProbs,
		interpFilter: defaultInterpFilterProbs, isInter: defaultIsInterProb, compMode: defaultCompModeProb,
		singleRef: defaultSingleRefProb, compRef: defaultCompRefProb, yMode: defaultYModeProbs,
		uvMode: defaultUVModeProbs, partition: defaultPartitionProbs, mvJoint: defaultMVJointProbs,
		mvSign: defaultMVSignProb, mvClass: defaultMVClassProbs, mvClass0Bit: defaultMVClass0BitProb,
		mvBits: defaultMVBitsProb, mvClass0Fr: defaultMVClass0FrProbs, mvFr: defaultMVFrProbs,
		mvClass0Hp: defaultMVClass0HpProb, mvHp: defaultMVHpProb,
	}
}

// counts hold how often each value of a syntax element was read in a frame,
// by the context it was read in (section 8.3). The probabilities of the
// frames after are drawn towards them.
type counts struct {
	intraMode    [4][10]uint32
	uvMode       [10][10]uint32
	partition    [16][4]uint32
	interpFilter [4][3]uint32
	interMode    [7][4]uint32
	txSize       [4][2][4]uint32
	isInter      [4][2]uint32
	compMode     [5][2]uint32
	singleRef    [5][2][2]uint32
	compRef      [5][2]uint32
	skip         [3][2]uint32
	mvJoint      [4]uint32
	mvSign       [2][2]uint32
	mvClass      [2][11]uint32
	mvClass0Bit  [2][2]uint32
	mvClass0Fr   [2][2][4]uint32
	mvClass0Hp   [2][2]uint32
	mvBits       [2][10][2]uint32
	mvFr         [2][4]uint32
	mvHp         [2][2]uint32
	token        [4][2][2][6][6][3]uint32
	moreCoefs    [4][2][2][6][6][2]uint32
}

// add adds the counts of another part of the frame. The struct is arrays of
// uint32 and nothing else, and is added as one.
func (c *counts) add(o *counts) {
	const n = unsafe.Sizeof(counts{}) / 4
	to, from := (*[n]uint32)(unsafe.Pointer(c)), (*[n]uint32)(unsafe.Pointer(o))
	for i, v := range from {
		to[i] += v
	}
}

// mergeProb moves a probability towards what was seen: a boolean read as
// zero ct0 times and as one ct1 times (section 8.4.1). sat is how many
// readings give the largest step, and most that step in 256ths.
func mergeProb(pre uint8, ct0, ct1, sat, most uint32) uint8 {
	den := ct0 + ct1
	seen := uint32(128)
	if den != 0 {
		seen = min(max((ct0*256+den>>1)/den, 1), 255)
	}
	factor := most * min(den, sat) / sat
	return uint8((uint32(pre)*(256-factor) + seen*factor + 128) >> 8)
}

// mergeProbs does the same for the probabilities of a tree from node i
// down, and returns how often the node was reached (section 8.4.2).
func mergeProbs(tree []int8, i int, probs []uint8, seen []uint32, sat, most uint32) uint32 {
	var l, r uint32
	if s := int(tree[i]); s <= 0 {
		l = seen[-s]
	} else {
		l = mergeProbs(tree, s, probs, seen, sat, most)
	}
	if s := int(tree[i+1]); s <= 0 {
		r = seen[-s]
	} else {
		r = mergeProbs(tree, s, probs, seen, sat, most)
	}
	probs[i>>1] = mergeProb(probs[i>>1], l, r, sat, most)
	return l + r
}

// adaptCoef draws the coefficient probabilities towards the counts of the
// frame (section 8.4.3).
func (p *probabilities) adaptCoef(c *counts, factor uint32) {
	for t := range p.coef {
		for i := range p.coef[t] {
			for j := range p.coef[t][i] {
				for k := range p.coef[t][i][j] {
					for l := range p.coef[t][i][j][k] {
						if k == 0 && l >= 3 {
							break
						}
						pr := p.coef[t][i][j][k][l][:]
						mergeProbs(smallTokenTree[:], 2, pr, c.token[t][i][j][k][l][:], 24, factor)
						mergeProbs(binaryTree[:], 0, pr, c.moreCoefs[t][i][j][k][l][:], 24, factor)
					}
				}
			}
		}
	}
}

// adaptOthers draws the other probabilities towards the counts of the
// frame (section 8.4.4).
func (p *probabilities) adaptOthers(c *counts, switchable, txSelect, highPrecision bool) {
	const sat, most = 20, 128
	one := func(pr *uint8, ct *[2]uint32) { *pr = mergeProb(*pr, ct[0], ct[1], sat, most) }
	many := func(tree []int8, pr []uint8, ct []uint32) { mergeProbs(tree, 0, pr, ct, sat, most) }
	for i := range p.isInter {
		one(&p.isInter[i], &c.isInter[i])
	}
	for i := range p.compMode {
		one(&p.compMode[i], &c.compMode[i])
	}
	for i := range p.compRef {
		one(&p.compRef[i], &c.compRef[i])
	}
	for i := range p.singleRef {
		for j := range p.singleRef[i] {
			one(&p.singleRef[i][j], &c.singleRef[i][j])
		}
	}
	for i := range p.interMode {
		many(interModeTree[:], p.interMode[i][:], c.interMode[i][:])
	}
	for i := range p.yMode {
		many(intraModeTree[:], p.yMode[i][:], c.intraMode[i][:])
	}
	for i := range p.uvMode {
		many(intraModeTree[:], p.uvMode[i][:], c.uvMode[i][:])
	}
	for i := range p.partition {
		many(partitionTree[:], p.partition[i][:], c.partition[i][:])
	}
	for i := range p.skip {
		one(&p.skip[i], &c.skip[i])
	}
	if switchable {
		for i := range p.interpFilter {
			many(interpFilterTree[:], p.interpFilter[i][:], c.interpFilter[i][:])
		}
	}
	if txSelect {
		for i := 0; i < 2; i++ {
			many(txSize8Tree[:], p.tx[1][i][:], c.txSize[1][i][:])
			many(txSize16Tree[:], p.tx[2][i][:], c.txSize[2][i][:])
			many(txSize32Tree[:], p.tx[3][i][:], c.txSize[3][i][:])
		}
	}
	many(mvJointTree[:], p.mvJoint[:], c.mvJoint[:])
	for i := 0; i < 2; i++ {
		one(&p.mvSign[i], &c.mvSign[i])
		many(mvClassTree[:], p.mvClass[i][:], c.mvClass[i][:])
		one(&p.mvClass0Bit[i], &c.mvClass0Bit[i])
		for j := range p.mvBits[i] {
			one(&p.mvBits[i][j], &c.mvBits[i][j])
		}
		for j := range p.mvClass0Fr[i] {
			many(mvFrTree[:], p.mvClass0Fr[i][j][:], c.mvClass0Fr[i][j][:])
		}
		many(mvFrTree[:], p.mvFr[i][:], c.mvFr[i][:])
		if highPrecision {
			one(&p.mvClass0Hp[i], &c.mvClass0Hp[i])
			one(&p.mvHp[i], &c.mvHp[i])
		}
	}
}
