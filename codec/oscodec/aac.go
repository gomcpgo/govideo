package oscodec

// aacRates are the sample rates of AAC in the order of their index in an
// AudioSpecificConfig (ISO/IEC 14496-3 Table 1.18).
var aacRates = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// nearestBitrate returns the bit rate within ranges that is closest to want,
// the higher of two that are equally close; want itself if there are none.
func nearestBitrate(want int, ranges [][2]float64) int {
	best, found := want, false
	for _, r := range ranges {
		lo, hi := int(r[0]), int(r[1])
		if lo <= 0 || hi < lo {
			continue
		}
		v := min(max(want, lo), hi)
		if d, bd := abs(v-want), abs(best-want); !found || d < bd || d == bd && v > best {
			best, found = v, true
		}
	}
	return best
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// aacChannelOrder maps, per channel count, each output position in the
// conventional order (L R C LFE Ls Rs, then extra surround pairs; with a
// single back centre, L R C LFE Cs Ls Rs) to its
// position in the order AAC codes the channels (centre first, LFE last:
// ISO/IEC 14496-3 Table 1.19), which is the order the decoder delivers.
//
// Eight channels are read as 7.1 with side and back surrounds, the front
// pair coded straight after the centre. That is channelConfiguration 12,
// and it is also what files signalling configuration 7 carry in practice
// (the table defines 7 as five front channels, L and R coded after Lc and
// Rc, but real files and other decoders do not use it that way). Reading
// them the other way sent the front pair through the downmix at -3 dB and
// the side surrounds at unity (govideo#2).
var aacChannelOrder = map[int][]int{
	3: {1, 2, 0},                // C L R
	4: {1, 2, 0, 3},             // C L R Cs
	5: {1, 2, 0, 3, 4},          // C L R Ls Rs
	6: {1, 2, 0, 5, 3, 4},       // C L R Ls Rs LFE
	7: {1, 2, 0, 6, 5, 3, 4},    // C L R Ls Rs Cs LFE
	8: {1, 2, 0, 7, 3, 4, 5, 6}, // C L R Ls Rs Lb Rb LFE
}

// aacLayout reads how an AudioSpecificConfig (ISO/IEC 14496-3 §1.6.2.1)
// lays out its channels: its channelConfiguration, of which 1 to 7 name a
// layout and 0 leaves the channels to a program config element (§4.4.1.1),
// and, with 0, how many of that element's syntactic elements are front
// channels (a centre and a pair are two). config is -1 if the configuration
// is too short to say, and front is -1 where there is no program config
// element to read.
func aacLayout(asc []byte) (config, front int) {
	at := 0 // in bits
	read := func(n int) int {
		v := 0
		for range n {
			if at/8 >= len(asc) {
				at = 8*len(asc) + 1
				return 0
			}
			v = v<<1 | int(asc[at/8]>>(7-at%8))&1
			at++
		}
		return v
	}
	aot := read(5) // audio object type, and its escape
	if aot == 31 {
		aot = 32 + read(6)
	}
	if read(4) == 15 { // sampling frequency index, or the frequency itself
		read(24)
	}
	config = read(4)
	if at > 8*len(asc) {
		return -1, -1
	}
	// The object types whose configuration is a GASpecificConfig, where the
	// program config element is: AAC Main, LC, SSR, LTP, scalable, TwinVQ and
	// their error-resilient forms.
	switch aot {
	case 1, 2, 3, 4, 6, 7, 17, 19, 20, 21, 22, 23:
	default:
		return config, -1
	}
	if config != 0 {
		return config, -1
	}
	read(1)           // frameLengthFlag
	if read(1) == 1 { // dependsOnCoreCoder
		read(14) // coreCoderDelay
	}
	read(1)         // extensionFlag
	read(4 + 2 + 4) // element_instance_tag, object_type, sampling_frequency_index
	front = read(4) // num_front_channel_elements
	if at > 8*len(asc) {
		return config, -1
	}
	return config, front
}
