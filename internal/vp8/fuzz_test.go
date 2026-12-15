package vp8

import (
	"os"
	"path/filepath"
	"testing"
)

// fuzzStream joins frames as FuzzDecode reads them: each after its length
// in three bytes.
func fuzzStream(frames ...[]byte) []byte {
	var out []byte
	for _, f := range frames {
		out = append(out, byte(len(f)), byte(len(f)>>8), byte(len(f)>>16))
		out = append(out, f...)
	}
	return out
}

// FuzzDecode decodes whatever it is given as the frames of one stream. A
// frame may be refused; the decoder must not fail otherwise, and a picture
// must be whole. With GOVIDEO_VP8_VECTORS set, the first frames of the test
// vectors are among the seeds, which reach every part of the format; the
// seeds made here have macroblocks of one kind only.
func FuzzDecode(f *testing.F) {
	f.Add(fuzzStream(
		testFrame{key: true, w: 40, h: 24, dc: 1, quantizer: 100}.write(3, 2),
		testFrame{ref: refIntra, dc: -2, hidden: true, alt: true, keepLast: true, quantizer: 100}.write(3, 2),
		testFrame{ref: refAlt, copyGolden: 2, quantizer: 100}.write(3, 2),
		testFrame{ref: refGolden, copyAlt: 1, quantizer: 100}.write(3, 2),
		testFrame{key: true, w: 20, h: 30, dc: 2, quantizer: 3}.write(2, 2),
		testFrame{ref: refLast, quantizer: 3}.write(2, 2),
	))
	if dir := os.Getenv("GOVIDEO_VP8_VECTORS"); dir != "" {
		files, _ := filepath.Glob(filepath.Join(dir, "*.ivf"))
		for _, path := range files {
			frames := ivfFrames(f, path)
			f.Add(fuzzStream(frames[:min(len(frames), 4)]...))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		d := NewDecoder()
		for len(data) >= 3 {
			n := min(int(data[0])|int(data[1])<<8|int(data[2])<<16, len(data)-3)
			frame := data[3 : 3+n]
			data = data[3+n:]
			// A key frame may state a picture of any size up to 16383 a
			// side, which is decoded whatever follows; those above the
			// size of the vectors are left out, to keep a run short.
			if len(frame) >= 10 && frame[0]&1 == 0 {
				w := int(frame[6]) | int(frame[7]&0x3f)<<8
				h := int(frame[8]) | int(frame[9]&0x3f)<<8
				if w*h > 320*240 {
					continue
				}
			}
			out, err := d.Decode(frame)
			if err != nil {
				if out != nil {
					t.Fatal("a picture with an error")
				}
				continue
			}
			if out != nil {
				if out.Width <= 0 || out.Height <= 0 || len(picture(out)) != out.Width*out.Height+2*((out.Width+1)/2)*((out.Height+1)/2) {
					t.Fatalf("picture of %dx%d is not whole", out.Width, out.Height)
				}
				out.Release()
			}
		}
	})
}
