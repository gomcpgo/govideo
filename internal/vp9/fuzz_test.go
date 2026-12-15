package vp9

import (
	"os"
	"path/filepath"
	"testing"
)

// fuzzStream joins packets as FuzzDecode reads them: each after its length
// in three bytes.
func fuzzStream(packets ...[]byte) []byte {
	var out []byte
	for _, p := range packets {
		out = append(out, byte(len(p)), byte(len(p)>>8), byte(len(p)>>16))
		out = append(out, p...)
	}
	return out
}

// FuzzDecode decodes whatever it is given as the packets of one stream. A
// frame may be refused; the decoder must not fail otherwise, and a picture
// must be whole. With GOVIDEO_VP9_VECTORS set, the first packets of the
// smaller test vectors are among the seeds, which reach every part of the
// format; the seeds made here have blocks of one kind only.
func FuzzDecode(f *testing.F) {
	f.Add(fuzzStream(
		testFrame{key: true, w: 128, h: 64, dc: 1}.write(2, 1),
		testFrame{intraOnly: true, hidden: true, w: 128, h: 64, dc: -1, refresh: 0b1100}.write(2, 1),
		testFrame{from: 2, refresh: 1}.write(2, 1),
		testFrame{existing: 4}.write(2, 1),
		testFrame{key: true, w: 64, h: 128}.write(1, 2),
		testFrame{from: 0}.write(1, 2),
	))
	if dir := os.Getenv("GOVIDEO_VP9_VECTORS"); dir != "" {
		files, _ := filepath.Glob(filepath.Join(dir, "vp90-2-*.webm"))
		for _, path := range files {
			if st, err := os.Stat(path); err != nil || st.Size() > 40000 {
				continue
			}
			packets := vectorPackets(f, path)
			f.Add(fuzzStream(packets[:min(len(packets), 3)]...))
		}
	}
	// Pictures up to the size of the vectors: a frame may state any size,
	// which is decoded whatever follows, and a run must stay short.
	maxSamples = 352 * 288
	f.Fuzz(func(t *testing.T, data []byte) {
		d := NewDecoder()
		for len(data) >= 3 {
			n := min(int(data[0])|int(data[1])<<8|int(data[2])<<16, len(data)-3)
			packet := data[3 : 3+n]
			data = data[3+n:]
			for _, frame := range Frames(packet) {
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
		}
	})
}
