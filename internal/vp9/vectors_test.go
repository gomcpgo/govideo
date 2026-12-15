package vp9

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gomcpgo/govideo/internal/container/matroska"
)

// vectorPackets returns the packets of a test vector: a WebM file, or an
// IVF file (a header of 32 bytes, then each frame after its size in 4 bytes
// and its time in 8).
func vectorPackets(t testing.TB, path string) [][]byte {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var packets [][]byte
	if len(data) >= 32 && string(data[:4]) == "DKIF" {
		for data = data[32:]; len(data) >= 12; {
			n := int(binary.LittleEndian.Uint32(data))
			if n > len(data)-12 {
				t.Fatalf("%s: frame %d is cut short", path, len(packets))
			}
			packets = append(packets, data[12:12+n])
			data = data[12+n:]
		}
		return packets
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	f, err := matroska.Open(context.Background(), file, int64(len(data)))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	rd := f.NewReader()
	for {
		p, err := rd.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		packets = append(packets, append([]byte(nil), p.Data...))
	}
	return packets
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

// TestVectors decodes the test vectors of the format (the files vp90-2-*
// with the .md5 file of each, from the libvpx test data:
// storage.googleapis.com/downloads.webmproject.org/test_data/libvpx/) and
// holds every picture to the checksum of the one the reference decoder
// gives. It is run by hand, with GOVIDEO_VP9_VECTORS naming the directory
// they are in.
func TestVectors(t *testing.T) {
	dir := os.Getenv("GOVIDEO_VP9_VECTORS")
	if dir == "" {
		t.Skip("GOVIDEO_VP9_VECTORS is not set")
	}
	sums, _ := filepath.Glob(filepath.Join(dir, "vp90-2-*.md5"))
	if len(sums) == 0 {
		t.Fatalf("no vectors in %s", dir)
	}
	for _, sum := range sums {
		path := strings.TrimSuffix(sum, ".md5")
		t.Run(filepath.Base(path), func(t *testing.T) {
			file, err := os.Open(sum)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			want := bufio.NewScanner(file)
			d := NewDecoder()
			shown := 0
			for i, packet := range vectorPackets(t, path) {
				// A packet shows one picture, the last of those its
				// frames show: a stream in layers has a frame for each
				// size in every packet, and the checksums are of the
				// largest.
				var f *Frame
				for _, data := range Frames(packet) {
					next, err := d.Decode(data)
					if err != nil {
						t.Fatalf("packet %d: %v", i, err)
					}
					if next != nil {
						if f != nil {
							f.Release()
						}
						f = next
					}
				}
				if f == nil {
					continue
				}
				if !want.Scan() {
					t.Fatalf("packet %d: more pictures than checksums", i)
				}
				sum := md5.Sum(picture(f))
				w, h := f.Width, f.Height
				f.Release()
				if hex.EncodeToString(sum[:]) != strings.Fields(want.Text())[0] {
					t.Fatalf("packet %d (picture %d, %dx%d): not the picture of the reference decoder", i, shown, w, h)
				}
				shown++
			}
			if want.Scan() {
				t.Errorf("%d pictures, and the reference decoder gives more", shown)
			}
		})
	}
}

// TestVectorsDamaged decodes the smaller test vectors with bytes of their
// packets changed, and with packets cut short and left out. Whatever comes
// of it, the decoder must go on. It is run by hand, like TestVectors.
func TestVectorsDamaged(t *testing.T) {
	dir := os.Getenv("GOVIDEO_VP9_VECTORS")
	if dir == "" {
		t.Skip("GOVIDEO_VP9_VECTORS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "vp90-2-*.webm"))
	seed := uint32(1)
	next := func(n int) int {
		seed = seed*1664525 + 1013904223
		return int(seed>>8) % n
	}
	pictures := 0
	for _, path := range files {
		if st, err := os.Stat(path); err != nil || st.Size() > 200000 {
			continue
		}
		packets := vectorPackets(t, path)
		for round := 0; round < 3; round++ {
			d := NewDecoder()
			for _, data := range packets {
				data = append([]byte(nil), data...)
				switch next(8) {
				case 0:
					continue // a packet is lost
				case 1:
					data = data[:next(len(data)+1)]
				case 2, 3, 4:
					// Past the first bytes, which hold the size of a
					// frame: a picture of another size is another stream.
					for k := next(4); k >= 0 && len(data) > 12; k-- {
						data[12+next(len(data)-12)] ^= byte(1 << next(8))
					}
				}
				for _, frame := range Frames(data) {
					f, err := d.Decode(frame)
					if err == nil && f != nil {
						picture(f) // every sample of it can be read
						pictures++
						f.Release()
					}
				}
			}
		}
	}
	t.Logf("%d pictures decoded from damaged streams", pictures)
}
