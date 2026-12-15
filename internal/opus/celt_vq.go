package opus

import "math"

// The shape of a band is a vector of N numbers whose magnitudes sum to K
// pulses (RFC 6716 §4.3.4.1, §4.3.4.2). The vectors of each N and K are
// numbered, and the stream holds the number.

// pvqURow says where the row of each N starts in pvqUData: U(N, K), the
// number of vectors of N dimensions and K pulses that do not start with a
// negative number, is kept for N <= K only, since U(N, K) = U(K, N).
var pvqURow = [15]int{0, 176, 351, 525, 698, 870, 1041, 1131, 1178, 1207, 1226, 1240, 1248, 1254, 1257}

func pvqU(n, k int) uint32 { return pvqUData[pvqURow[min(n, k)]+max(n, k)] }

// pvqV is the number of vectors of n dimensions and k pulses.
func pvqV(n, k int) uint32 { return pvqU(n, k) + pvqU(n, k+1) }

// maxBandSamples is the widest band of the longest frame, in samples.
const maxBandSamples = 176

// decodePulses reads the vector of n dimensions and k pulses into y and
// returns the sum of its squares; n is at least 2 and k at least 1.
func decodePulses(y []int32, n, k int, dec *rangeDecoder) float32 {
	i := dec.uint(pvqV(n, k))
	var yy int32
	j := 0
	for n > 2 {
		var p uint32
		var s, k0 int
		if k >= n {
			row := pvqUData[pvqURow[n]:]
			p = row[k+1]
			if i >= p {
				s = -1
				i -= p
			}
			k0 = k
			if q := row[n]; q > i {
				k = n
				for {
					k--
					p = pvqU(k, n)
					if p <= i {
						break
					}
				}
			} else {
				for p = row[k]; p > i; p = row[k] {
					k--
				}
			}
			i -= p
			val := int32((k0 - k + s) ^ s)
			y[j] = val
			yy += val * val
		} else {
			p = pvqU(k, n)
			q := pvqU(k+1, n)
			if p <= i && i < q {
				i -= p
				y[j] = 0
			} else {
				if i >= q {
					s = -1
					i -= q
				}
				k0 = k
				for {
					k--
					p = pvqU(k, n)
					if p <= i {
						break
					}
				}
				i -= p
				val := int32((k0 - k + s) ^ s)
				y[j] = val
				yy += val * val
			}
		}
		j++
		n--
	}
	// Two dimensions are left.
	p := uint32(2*k + 1)
	s := 0
	if i >= p {
		s = -1
		i -= p
	}
	k0 := k
	k = int((i + 1) >> 1)
	if k != 0 {
		i -= uint32(2*k - 1)
	}
	val := int32((k0 - k + s) ^ s)
	y[j] = val
	yy += val * val
	s = -int(i)
	val = int32((k + s) ^ s)
	y[j+1] = val
	yy += val * val
	return float32(yy)
}

func expRotation1(x []float32, n, stride int, c, s float32) {
	ms := -s
	for i := 0; i < n-stride; i++ {
		x1, x2 := x[i], x[i+stride]
		x[i+stride] = c*x2 + s*x1
		x[i] = c*x1 + ms*x2
	}
	for i := n - 2*stride - 1; i >= 0; i-- {
		x1, x2 := x[i], x[i+stride]
		x[i+stride] = c*x2 + s*x1
		x[i] = c*x1 + ms*x2
	}
}

// Values of the spread decision.
const (
	spreadNone = iota
	spreadLight
	spreadNormal
	spreadAggressive
)

// expRotation spreads the pulses of a decoded vector over its neighbours
// (RFC 6716 §4.3.4.3), so that a band of few pulses is not a few tones.
func expRotation(x []float32, n, dir, stride, k, spread int) {
	if 2*k >= n || spread == spreadNone {
		return
	}
	factor := [3]int{15, 10, 5}[spread-1]
	gain := float32(n) / float32(n+factor*k)
	theta := 0.5 * (gain * gain)
	c := float32(math.Cos(float64(0.5 * celtPi * theta)))
	s := float32(math.Cos(float64(0.5 * celtPi * (1 - theta))))
	stride2 := 0
	if n >= 8*stride {
		stride2 = 1
		for (stride2*stride2+stride2)*stride+stride>>2 < n {
			stride2++
		}
	}
	n /= stride
	for i := 0; i < stride; i++ {
		if dir < 0 {
			if stride2 != 0 {
				expRotation1(x[i*n:], n, stride2, s, c)
			}
			expRotation1(x[i*n:], n, 1, c, s)
		} else {
			expRotation1(x[i*n:], n, 1, c, -s)
			if stride2 != 0 {
				expRotation1(x[i*n:], n, stride2, s, -c)
			}
		}
	}
}

// celtPi is pi as the reference writes it.
const celtPi = float32(3.141592653)

// algUnquant decodes the shape of a band of n samples and k pulses into x,
// scaled to the length gain, and returns a mask of which of its b blocks
// hold a pulse.
func algUnquant(x []float32, n, k, spread, b int, dec *rangeDecoder, gain float32) uint32 {
	var iy [maxBandSamples]int32
	ryy := decodePulses(iy[:n], n, k, dec)
	g := 1 / float32(math.Sqrt(float64(ryy))) * gain
	for i := 0; i < n; i++ {
		x[i] = g * float32(iy[i])
	}
	expRotation(x, n, -1, b, k, spread)
	if b <= 1 {
		return 1
	}
	n0 := n / b
	var mask uint32
	for i := 0; i < b; i++ {
		var tmp int32
		for j := 0; j < n0; j++ {
			tmp |= iy[i*n0+j]
		}
		if tmp != 0 {
			mask |= 1 << uint(i)
		}
	}
	return mask
}

// renormalise scales x to the length gain.
func renormalise(x []float32, n int, gain float32) {
	e := float32(1e-15)
	for _, v := range x[:n] {
		e += v * v
	}
	g := 1 / float32(math.Sqrt(float64(e))) * gain
	for i := range x[:n] {
		x[i] *= g
	}
}
