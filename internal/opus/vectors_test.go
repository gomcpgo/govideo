package opus

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/gomcpgo/govideo/internal/codechdr"
)

// TestVectors decodes the test vectors of RFC 8251 (the files
// testvectorNN.bit, with the reference's decode testvectorNN.dec beside
// each; opus-codec.org/testvectors). They are not in the repository: name
// their directory in GOVIDEO_OPUS_VECTORS.
//
// A .bit file is a run of packets, each behind its length and the state the
// encoder's range coder ended the packet in. The decoder must end every
// packet in that state, which holds the reading of every symbol of the
// stream to the encoder's writing of it, whether one channel is given out
// or two. The samples of the stereo decode must be the reference's to
// within one step of its 16 bits. (The standard asks for less: its measure,
// opus_compare, passes a decode whose spectrum is near the reference's.)
func TestVectors(t *testing.T) {
	dir := os.Getenv("GOVIDEO_OPUS_VECTORS")
	if dir == "" {
		t.Skip("GOVIDEO_OPUS_VECTORS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "testvector*.bit"))
	if len(files) == 0 {
		t.Fatalf("no testvector*.bit in %s", dir)
	}
	for _, file := range files {
		name := filepath.Base(file[:len(file)-4])
		for _, channels := range []int{2, 1} {
			t.Run(fmt.Sprintf("%s/%dch", name, channels), func(t *testing.T) {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				want, err := os.ReadFile(file[:len(file)-4] + ".dec")
				if err != nil {
					t.Fatal(err)
				}
				dec, err := NewDecoder(channels, 1, channels-1, []byte{0, 1}[:channels], 0)
				if err != nil {
					t.Fatal(err)
				}
				var got []float32
				packets, wrong := 0, 0
				for len(data) >= 8 {
					n := int(binary.BigEndian.Uint32(data))
					rng := binary.BigEndian.Uint32(data[4:])
					if n > len(data)-8 {
						t.Fatalf("packet %d runs past the end of the file", packets)
					}
					pcm, err := dec.Decode(data[8 : 8+n])
					if err != nil {
						t.Fatalf("packet %d: %v", packets, err)
					}
					if dec.FinalRange() != rng {
						if wrong == 0 {
							t.Errorf("packet %d (first byte %#02x, %d bytes): range coder ends in %#08x, the encoder's in %#08x", packets, data[8], n, dec.FinalRange(), rng)
						}
						wrong++
					}
					got = append(got, pcm...)
					data = data[8+n:]
					packets++
				}
				if wrong > 0 {
					t.Errorf("%d of %d packets end in another state than the encoder's", wrong, packets)
				}
				if len(got)/channels != len(want)/4 {
					t.Fatalf("decoded %d samples a channel, the reference %d", len(got)/channels, len(want)/4)
				}
				if channels == 1 {
					return // the reference's decode is in stereo
				}
				var maxDiff float64
				for i := range got {
					ref := float64(int16(binary.LittleEndian.Uint16(want[2*i:]))) / 32768
					maxDiff = max(maxDiff, math.Abs(float64(got[i])-ref))
				}
				t.Logf("%d packets, largest difference %.2g of full scale", packets, maxDiff)
				if maxDiff > 1.0/32768 {
					t.Errorf("largest difference from the reference %.3g of full scale, more than a 16-bit step", maxDiff)
				}
			})
		}
	}
}

// TestVectorsDamaged decodes the test vectors with their packets damaged:
// bits changed, packets cut short, packets left out. Nothing is known of
// what such a stream should sound like; the decoder must go through it, give
// each packet it accepts the length its first bytes state, and give numbers.
func TestVectorsDamaged(t *testing.T) {
	dir := os.Getenv("GOVIDEO_OPUS_VECTORS")
	if dir == "" {
		t.Skip("GOVIDEO_OPUS_VECTORS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "testvector*.bit"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for seed := uint64(1); seed <= 3; seed++ {
			rng := rand.New(rand.NewPCG(seed, 99))
			for _, channels := range []int{1, 2} {
				dec, _ := NewDecoder(channels, 1, channels-1, []byte{0, 1}[:channels], 0)
				rest := data
				for n := 0; len(rest) >= 8; n++ {
					size := int(binary.BigEndian.Uint32(rest))
					if size > len(rest)-8 {
						break
					}
					packet := append([]byte(nil), rest[8:8+size]...)
					rest = rest[8+size:]
					switch rng.IntN(6) {
					case 0: // as it is
					case 1:
						continue // left out
					case 2:
						packet = packet[:rng.IntN(len(packet)+1)]
					default:
						for k := rng.IntN(4) + 1; k > 0 && len(packet) > 0; k-- {
							packet[rng.IntN(len(packet))] ^= 1 << rng.IntN(8)
						}
					}
					pcm, err := dec.Decode(packet)
					if err != nil {
						continue
					}
					if want, ok := codechdr.OpusPacketSamples(packet); !ok || len(pcm) != want*channels {
						t.Fatalf("%s, packet %d: %d samples, its first bytes state %d (%v)", filepath.Base(file), n, len(pcm)/channels, want, ok)
					}
					for _, v := range pcm {
						if v != v || math.IsInf(float64(v), 0) {
							t.Fatalf("%s, packet %d: a sample that is not a number", filepath.Base(file), n)
						}
					}
				}
			}
		}
	}
}
