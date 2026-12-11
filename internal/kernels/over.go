package kernels

// OverShift is the number of fractional bits in the weight Over takes: a
// weight of 1<<OverShift lays the picture over at its own transparency.
const OverShift = 8

// div255 is x/255 rounded to nearest, for x up to 255*255.
func div255(x uint32) uint32 {
	x += 128
	return (x + x>>8) >> 8
}

// Over lays a picture with transparency over dst, len(dst) samples of each.
// The picture is premultiplied: a holds how opaque it is at each sample, 0
// to 255, and p its samples already multiplied by that (colour × a / 255),
// so p must not exceed a. The whole picture is made more transparent by the
// weight w, from 0 (nothing of it) to 1<<OverShift (as it is).
//
// A sample becomes
//
//	p' + dst × (255 − a') / 255
//
// rounded to nearest, where p' and a' are p and a times w/2^OverShift, each
// rounded to nearest. Where a is 0 the sample is left as it is; where the
// picture is opaque and w is whole, the sample becomes p. Everything fits 16
// bits. dst must not overlap p or a.
func Over(dst, p, a []byte, w int32) {
	n := len(dst)
	p, a = p[:n], a[:n]
	if w >= 1<<OverShift {
		for i, av := range a {
			switch av {
			case 0:
			case 255:
				dst[i] = p[i]
			default:
				dst[i] = byte(uint32(p[i]) + div255(uint32(dst[i])*uint32(255-av)))
			}
		}
		return
	}
	if w <= 0 {
		return
	}
	const round = 1 << (OverShift - 1)
	wv := uint32(w)
	for i, av := range a {
		if av == 0 {
			continue
		}
		e := (uint32(av)*wv + round) >> OverShift
		pp := (uint32(p[i])*wv + round) >> OverShift
		dst[i] = byte(pp + div255(uint32(dst[i])*(255-e)))
	}
}
