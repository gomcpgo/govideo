package opus

// The inverse transform of the CELT layer (RFC 6716 §4.3.7): an inverse
// MDCT of 120, 240, 480 or 960 coefficients, done as a complex FFT of a
// quarter of the block's length between two rotations. The numbers of a
// complex value lie side by side in a slice of float32, real part first.

// fftState describes the FFT of nfft points: its factors as pairs (radix,
// what is left), how far apart its twiddles lie in the table of the longest,
// and the order the input is put in.
type fftState struct {
	nfft    int
	shift   uint
	factors [10]int
	bitrev  []int16
}

var fftStates = [4]fftState{
	{480, 0, [10]int{5, 96, 3, 32, 4, 8, 2, 4, 4, 1}, fftBitrev480[:]},
	{240, 1, [10]int{5, 48, 3, 16, 4, 4, 4, 1}, fftBitrev240[:]},
	{120, 2, [10]int{5, 24, 3, 8, 2, 4, 4, 1}, fftBitrev120[:]},
	{60, 3, [10]int{5, 12, 3, 4, 4, 1}, fftBitrev60[:]},
}

func bfly2(f []float32, n int) {
	const tw = float32(0.7071067812)
	for i := 0; i < n; i++ {
		o := f[16*i : 16*i+16]
		tr, ti := o[8], o[9]
		o[8], o[9] = o[0]-tr, o[1]-ti
		o[0] += tr
		o[1] += ti
		tr, ti = (o[10]+o[11])*tw, (o[11]-o[10])*tw
		o[10], o[11] = o[2]-tr, o[3]-ti
		o[2] += tr
		o[3] += ti
		tr, ti = o[13], -o[12]
		o[12], o[13] = o[4]-tr, o[5]-ti
		o[4] += tr
		o[5] += ti
		tr, ti = (o[15]-o[14])*tw, -(o[15]+o[14])*tw
		o[14], o[15] = o[6]-tr, o[7]-ti
		o[6] += tr
		o[7] += ti
	}
}

func bfly4(f []float32, fstride, m, n, mm int) {
	if m == 1 {
		for i := 0; i < n; i++ {
			o := f[8*i : 8*i+8]
			s0r, s0i := o[0]-o[4], o[1]-o[5]
			o[0] += o[4]
			o[1] += o[5]
			s1r, s1i := o[2]+o[6], o[3]+o[7]
			o[4], o[5] = o[0]-s1r, o[1]-s1i
			o[0] += s1r
			o[1] += s1i
			s1r, s1i = o[2]-o[6], o[3]-o[7]
			o[2], o[3] = s0r+s1i, s0i-s1r
			o[6], o[7] = s0r-s1i, s0i+s1r
		}
		return
	}
	for i := 0; i < n; i++ {
		o := f[2*i*mm:]
		for j := 0; j < m; j++ {
			t1, t2, t3 := fftTwiddles[j*fstride], fftTwiddles[j*fstride*2], fftTwiddles[j*fstride*3]
			a, b, c, d := 2*j, 2*(j+m), 2*(j+2*m), 2*(j+3*m)
			s0r, s0i := o[b]*t1[0]-o[b+1]*t1[1], o[b]*t1[1]+o[b+1]*t1[0]
			s1r, s1i := o[c]*t2[0]-o[c+1]*t2[1], o[c]*t2[1]+o[c+1]*t2[0]
			s2r, s2i := o[d]*t3[0]-o[d+1]*t3[1], o[d]*t3[1]+o[d+1]*t3[0]
			s5r, s5i := o[a]-s1r, o[a+1]-s1i
			o[a] += s1r
			o[a+1] += s1i
			s3r, s3i := s0r+s2r, s0i+s2i
			s4r, s4i := s0r-s2r, s0i-s2i
			o[c], o[c+1] = o[a]-s3r, o[a+1]-s3i
			o[a] += s3r
			o[a+1] += s3i
			o[b], o[b+1] = s5r+s4i, s5i-s4r
			o[d], o[d+1] = s5r-s4i, s5i+s4r
		}
	}
}

func bfly3(f []float32, fstride, m, n, mm int) {
	epi3i := fftTwiddles[fstride*m][1]
	for i := 0; i < n; i++ {
		o := f[2*i*mm:]
		for j := 0; j < m; j++ {
			t1, t2 := fftTwiddles[j*fstride], fftTwiddles[j*fstride*2]
			a, b, c := 2*j, 2*(j+m), 2*(j+2*m)
			s1r, s1i := o[b]*t1[0]-o[b+1]*t1[1], o[b]*t1[1]+o[b+1]*t1[0]
			s2r, s2i := o[c]*t2[0]-o[c+1]*t2[1], o[c]*t2[1]+o[c+1]*t2[0]
			s3r, s3i := s1r+s2r, s1i+s2i
			s0r, s0i := s1r-s2r, s1i-s2i
			o[b], o[b+1] = o[a]-s3r*0.5, o[a+1]-s3i*0.5
			s0r *= epi3i
			s0i *= epi3i
			o[a] += s3r
			o[a+1] += s3i
			o[c], o[c+1] = o[b]+s0i, o[b+1]-s0r
			o[b] -= s0i
			o[b+1] += s0r
		}
	}
}

func bfly5(f []float32, fstride, m, n, mm int) {
	ya, yb := fftTwiddles[fstride*m], fftTwiddles[fstride*2*m]
	for i := 0; i < n; i++ {
		o := f[2*i*mm:]
		for u := 0; u < m; u++ {
			i0, i1, i2, i3, i4 := 2*u, 2*(u+m), 2*(u+2*m), 2*(u+3*m), 2*(u+4*m)
			t1, t2, t3, t4 := fftTwiddles[u*fstride], fftTwiddles[2*u*fstride], fftTwiddles[3*u*fstride], fftTwiddles[4*u*fstride]
			s0r, s0i := o[i0], o[i0+1]
			s1r, s1i := o[i1]*t1[0]-o[i1+1]*t1[1], o[i1]*t1[1]+o[i1+1]*t1[0]
			s2r, s2i := o[i2]*t2[0]-o[i2+1]*t2[1], o[i2]*t2[1]+o[i2+1]*t2[0]
			s3r, s3i := o[i3]*t3[0]-o[i3+1]*t3[1], o[i3]*t3[1]+o[i3+1]*t3[0]
			s4r, s4i := o[i4]*t4[0]-o[i4+1]*t4[1], o[i4]*t4[1]+o[i4+1]*t4[0]
			s7r, s7i := s1r+s4r, s1i+s4i
			s10r, s10i := s1r-s4r, s1i-s4i
			s8r, s8i := s2r+s3r, s2i+s3i
			s9r, s9i := s2r-s3r, s2i-s3i
			o[i0] += s7r + s8r
			o[i0+1] += s7i + s8i
			s5r := s0r + (s7r*ya[0] + s8r*yb[0])
			s5i := s0i + (s7i*ya[0] + s8i*yb[0])
			s6r := s10i*ya[1] + s9i*yb[1]
			s6i := -(s10r*ya[1] + s9r*yb[1])
			o[i1], o[i1+1] = s5r-s6r, s5i-s6i
			o[i4], o[i4+1] = s5r+s6r, s5i+s6i
			s11r := s0r + (s7r*yb[0] + s8r*ya[0])
			s11i := s0i + (s7i*yb[0] + s8i*ya[0])
			s12r := s9i*ya[1] - s10i*yb[1]
			s12i := s10r*yb[1] - s9r*ya[1]
			o[i2], o[i2+1] = s11r+s12r, s11i+s12i
			o[i3], o[i3+1] = s11r-s12r, s11i-s12i
		}
	}
}

// fft transforms the points of f, which are already in the order of
// st.bitrev, in place.
func fft(st *fftState, f []float32) {
	var fstride [6]int
	fstride[0] = 1
	l := 0
	for {
		p, m := st.factors[2*l], st.factors[2*l+1]
		fstride[l+1] = fstride[l] * p
		l++
		if m == 1 {
			break
		}
	}
	m := st.factors[2*l-1]
	for i := l - 1; i >= 0; i-- {
		m2 := 1
		if i != 0 {
			m2 = st.factors[2*i-1]
		}
		switch st.factors[2*i] {
		case 2:
			bfly2(f, fstride[i])
		case 4:
			bfly4(f, fstride[i]<<st.shift, m, fstride[i], m2)
		case 3:
			bfly3(f, fstride[i]<<st.shift, m, fstride[i], m2)
		case 5:
			bfly5(f, fstride[i]<<st.shift, m, fstride[i], m2)
		}
		m = m2
	}
}

// mdctTrig returns the rotations of the transform of 1920>>shift samples.
func mdctTrig(shift int) []float32 {
	n, off := 1920, 0
	for i := 0; i < shift; i++ {
		n >>= 1
		off += n
	}
	return mdctTwiddles[off:]
}

// mdctBackward is the inverse MDCT of the 960>>shift coefficients in[0],
// in[stride], ... . The samples go to out, which is that many and an
// overlap long: its first half overlap holds the end of the block before,
// which the start of this one is added to through the window, and the last
// half overlap is left for the next block to do the same.
func mdctBackward(in []float32, stride int, out []float32, overlap, shift int) {
	n := 1920 >> uint(shift)
	n2, n4 := n>>1, n>>2
	t := mdctTrig(shift)
	st := &fftStates[shift]
	yp := out[overlap>>1:]
	// Pre-rotate, into the order the FFT wants.
	for i := 0; i < n4; i++ {
		rev := int(st.bitrev[i])
		x1, x2 := in[2*i*stride], in[stride*(n2-1-2*i)]
		yp[2*rev+1] = x2*t[i] + x1*t[n4+i]
		yp[2*rev] = x1*t[i] - x2*t[n4+i]
	}
	fft(st, yp[:n2])
	// Post-rotate and put the two halves in place, from both ends at once.
	for i := 0; i < (n4+1)>>1; i++ {
		a, b := 2*i, n2-2-2*i
		re, im := yp[a+1], yp[a]
		t0, t1 := t[i], t[n4+i]
		yr, yi := re*t0+im*t1, re*t1-im*t0
		re, im = yp[b+1], yp[b]
		yp[a] = yr
		yp[b+1] = yi
		t0, t1 = t[n4-i-1], t[n2-i-1]
		yr, yi = re*t0+im*t1, re*t1-im*t0
		yp[b] = yr
		yp[a+1] = yi
	}
	// Mirror on both sides for the overlap.
	for i := 0; i < overlap/2; i++ {
		x1, x2 := out[overlap-1-i], out[i]
		w1, w2 := celtWindow[i], celtWindow[overlap-1-i]
		out[i] = w2*x2 - w1*x1
		out[overlap-1-i] = w1*x2 + w2*x1
	}
}
