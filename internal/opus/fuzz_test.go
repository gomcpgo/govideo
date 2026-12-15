package opus

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// FuzzDecode feeds a decoder packets that are not Opus, or not quite: it
// must return samples or an error, and never read outside a packet or its
// own tables. The first bytes choose the channels and how many packets the
// rest is cut into, so that a decoder meets them with the state earlier
// ones left. With the test vectors at hand (GOVIDEO_OPUS_VECTORS, see
// TestVectors) their packets are seeds too, which takes the fuzzer far
// deeper into the decoder than bytes made up here do.
func FuzzDecode(f *testing.F) {
	// A frame of each mode, mono and stereo, with a little of everything
	// after its first byte.
	for _, toc := range []byte{0x00, 0x08, 0x0c, 0x18, 0x4c, 0x60, 0x6c, 0x78, 0x80, 0x9c, 0xe4, 0xfc, 0xfd, 0xfe, 0xff} {
		f.Add([]byte{2, 3, toc, 0x8f, 0x12, 0xff, 0x00, 0x55, 0xaa, 0x31, 0xc4, 0x7e, 0x01, 0x80, toc, 0x03, 0x41, 0x99, 0x20, 0xfe})
	}
	files, _ := filepath.Glob(filepath.Join(os.Getenv("GOVIDEO_OPUS_VECTORS"), "testvector*.bit"))
	for _, file := range files {
		data, _ := os.ReadFile(file)
		// Runs of four packets from places through the file.
		for at, n := 0, 0; len(data)-at >= 8; n++ {
			size := int(binary.BigEndian.Uint32(data[at:]))
			if size > len(data)-at-8 {
				break
			}
			if n%97 == 0 {
				seed := []byte{1, 3}
				for end, k := at, 0; k < 4 && len(data)-end >= 8; k++ {
					sz := int(binary.BigEndian.Uint32(data[end:]))
					if sz > len(data)-end-8 {
						break
					}
					seed = append(seed, data[end+8:end+8+sz]...)
					end += 8 + sz
				}
				f.Add(seed)
			}
			at += 8 + size
		}
	}
	f.Add([]byte{1, 1, 0xff, 0xff})
	f.Add([]byte{6, 2, 0xfc, 0x00, 0xfc, 0x01, 0x02, 0x03})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 {
			return
		}
		layouts := []struct {
			channels, streams, coupled int
			mapping                    []byte
		}{
			{1, 1, 0, []byte{0}},
			{2, 1, 1, []byte{0, 1}},
			{2, 1, 0, []byte{0, 0}},
			{6, 4, 2, []byte{0, 4, 1, 2, 3, 5}},
			{3, 2, 1, []byte{0, 255, 2}},
		}
		l := layouts[int(data[0])%len(layouts)]
		parts := int(data[1])%8 + 1
		data = data[2:]
		dec, err := NewDecoder(l.channels, l.streams, l.coupled, l.mapping, 0)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < parts; i++ {
			lo, hi := len(data)*i/parts, len(data)*(i+1)/parts
			pcm, err := dec.Decode(data[lo:hi])
			if err == nil && (len(pcm)%l.channels != 0 || len(pcm)/l.channels > maxPacketSamples) {
				t.Fatalf("%d samples for %d channels", len(pcm), l.channels)
			}
			for _, v := range pcm {
				if v != v {
					t.Fatal("a sample that is not a number")
				}
			}
		}
	})
}
