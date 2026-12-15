package vp8

import (
	"bufio"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ivfFrames returns the frames of an IVF file, the container of the test
// vectors: a header of 32 bytes, then each frame after its size in 4 bytes
// and its time in 8.
func ivfFrames(t testing.TB, path string) [][]byte {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		t.Fatalf("%s: not an IVF file", path)
	}
	var frames [][]byte
	for data = data[32:]; len(data) >= 12; {
		n := int(binary.LittleEndian.Uint32(data))
		if n > len(data)-12 {
			t.Fatalf("%s: frame %d is cut short", path, len(frames))
		}
		frames = append(frames, data[12:12+n])
		data = data[12+n:]
	}
	return frames
}

// picture returns the planes of a frame one after another, without the
// samples beyond its width and height.
func picture(f *Frame) []byte {
	var out []byte
	for i := 0; i < 3; i++ {
		w, h := f.Width, f.Height
		if i > 0 {
			w, h = (w+1)/2, (h+1)/2
		}
		pix, stride := f.Plane(i)
		for y := 0; y < h; y++ {
			out = append(out, pix[y*stride:][:w]...)
		}
	}
	return out
}

// TestVectors decodes the test vectors of the format (the files
// vp80-00-comprehensive-001.ivf to 018, with the .md5 file of each, from
// github.com/webmproject/vp8-test-vectors) and holds every picture to the
// checksum of the one the encoder's own decoder gives. It is run by hand,
// with GOVIDEO_VP8_VECTORS naming the directory they are in.
func TestVectors(t *testing.T) {
	dir := os.Getenv("GOVIDEO_VP8_VECTORS")
	if dir == "" {
		t.Skip("GOVIDEO_VP8_VECTORS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.ivf"))
	if len(files) == 0 {
		t.Fatalf("no .ivf files in %s", dir)
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			sums, err := os.Open(path + ".md5")
			if err != nil {
				t.Fatal(err)
			}
			defer sums.Close()
			want := bufio.NewScanner(sums)
			d := NewDecoder()
			shown := 0
			for i, data := range ivfFrames(t, path) {
				f, err := d.Decode(data)
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if f == nil {
					continue
				}
				if !want.Scan() {
					t.Fatalf("frame %d: more pictures than checksums", i)
				}
				sum := md5.Sum(picture(f))
				f.Release()
				if got := hex.EncodeToString(sum[:]); got != strings.Fields(want.Text())[0] {
					t.Fatalf("frame %d (picture %d, %dx%d): not the picture of the reference decoder", i, shown, f.Width, f.Height)
				}
				shown++
			}
			if want.Scan() {
				t.Errorf("%d pictures, and the reference decoder gives more", shown)
			}
		})
	}
}

// TestVectorsDamaged decodes the test vectors with bytes of their frames
// changed, and with frames cut short and left out. Whatever comes of it,
// the decoder must go on. It is run by hand, like TestVectors.
func TestVectorsDamaged(t *testing.T) {
	dir := os.Getenv("GOVIDEO_VP8_VECTORS")
	if dir == "" {
		t.Skip("GOVIDEO_VP8_VECTORS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.ivf"))
	seed := uint32(1)
	next := func(n int) int {
		seed = seed*1664525 + 1013904223
		return int(seed>>8) % n
	}
	pictures := 0
	for _, path := range files {
		frames := ivfFrames(t, path)
		for round := 0; round < 20; round++ {
			d := NewDecoder()
			for _, data := range frames {
				data = append([]byte(nil), data...)
				switch next(8) {
				case 0:
					continue // a frame is lost
				case 1:
					data = data[:next(len(data)+1)]
				case 2, 3, 4:
					// Past the first bytes of a key frame, which hold its
					// size: a picture of another size is another stream.
					for k := next(4); k >= 0 && len(data) > 10; k-- {
						data[10+next(len(data)-10)] ^= byte(1 << next(8))
					}
				}
				f, err := d.Decode(data)
				if err == nil && f != nil {
					picture(f) // every sample of it can be read
					pictures++
					f.Release()
				}
			}
		}
	}
	t.Logf("%d pictures decoded from damaged streams", pictures)
}
