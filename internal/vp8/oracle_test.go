package vp8

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/gomcpgo/govideo/internal/oracle"
)

// TestStreamsAgainstFFmpeg decodes streams written here and holds the
// pictures to ffmpeg's. The first two are made for the two places where
// the decoder follows the text of the RFC and not the reference decoder
// printed in it: the test vectors pass with either answer, these do not.
func TestStreamsAgainstFFmpeg(t *testing.T) {
	oracle.Require(t)
	const w, h = 64, 48
	for _, c := range []struct {
		name   string
		frames []testFrame
	}{
		// A change of the filter level that a later frame does not send
		// again keeps its value (the RFC's decoder makes it zero). The
		// steps between the macroblocks are filtered at level 20 and not
		// at level 10.
		{"filter_deltas_kept", []testFrame{
			{key: true, w: w, h: h, dc: 4, quantizer: 127, level: 10, deltas: 1, delta: 10},
			{ref: refIntra, dc: 4, quantizer: 127, level: 10, deltas: 2},
			{ref: refIntra, dc: 4, quantizer: 127, level: 10},
		}},
		// In a frame without skip flags every macroblock has its
		// coefficients read (the RFC's decoder goes by the flags of the
		// frame before).
		{"no_skip_flags", []testFrame{
			{key: true, w: w, h: h, dc: 1, quantizer: 127},
			{ref: refLast, quantizer: 127},
			{ref: refIntra, dc: 3, quantizer: 127, noSkip: true},
		}},
		// Three pictures in the three reference frames, and copies from
		// one to another. (A frame that copies the golden and the altref
		// frame into each other is not here: ffmpeg exchanges them, the
		// reference decoder does not. TestCopiesBothWays.)
		{"copies", []testFrame{
			{key: true, w: w, h: h, dc: 1, quantizer: 100},
			{ref: refIntra, dc: -2, quantizer: 100, hidden: true, alt: true, keepLast: true},
			{ref: refIntra, dc: 3, quantizer: 100, golden: true, keepLast: true},
			{ref: refLast, quantizer: 100, keepLast: true, copyGolden: 2},
			{ref: refGolden, quantizer: 100, keepLast: true},
			{ref: refAlt, quantizer: 100, keepLast: true},
			{ref: refLast, quantizer: 100, copyGolden: 1},
			{ref: refGolden, quantizer: 100, copyAlt: 2},
			{ref: refAlt, quantizer: 100},
		}},
		// The loop filter over pictures of plain steps, at each strength.
		{"filter_levels", []testFrame{
			{key: true, w: w, h: h, dc: 2, quantizer: 127, level: 8},
			{ref: refIntra, dc: 3, quantizer: 127, level: 25},
			{ref: refIntra, dc: -4, quantizer: 127, level: 63},
			{ref: refIntra, dc: 1, quantizer: 127, level: 40, deltas: 1, delta: -30},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			// An IVF file: a header of 32 bytes, then each frame after
			// its size and its time.
			file := append([]byte("DKIF\x00\x00\x20\x00VP80"), make([]byte, 20)...)
			binary.LittleEndian.PutUint16(file[12:], w)
			binary.LittleEndian.PutUint16(file[14:], h)
			binary.LittleEndian.PutUint32(file[16:], 30)
			binary.LittleEndian.PutUint32(file[20:], 1)
			binary.LittleEndian.PutUint32(file[24:], uint32(len(c.frames)))
			d := NewDecoder()
			var got []byte
			shown := 0
			for i, f := range c.frames {
				data := f.write((w+15)/16, (h+15)/16)
				file = binary.LittleEndian.AppendUint32(file, uint32(len(data)))
				file = binary.LittleEndian.AppendUint64(file, uint64(shown))
				file = append(file, data...)
				out, err := d.Decode(data)
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if out != nil {
					got = append(got, picture(out)...)
					out.Release()
					shown++
				}
			}
			path := filepath.Join(t.TempDir(), c.name+".ivf")
			if err := os.WriteFile(path, file, 0o644); err != nil {
				t.Fatal(err)
			}
			want := oracle.FFmpegOutput(t, "-i", path, "-noautoscale", "-fps_mode", "passthrough", "-pix_fmt", "yuv420p", "-f", "rawvideo", "-")
			size := w*h + 2*(w/2)*(h/2)
			if len(want) != len(got) {
				t.Fatalf("%d pictures, ffmpeg decodes %d", len(got)/size, len(want)/size)
			}
			for i := 0; i < shown; i++ {
				if !bytes.Equal(got[i*size:][:size], want[i*size:][:size]) {
					t.Errorf("picture %d is not ffmpeg's", i)
				}
			}
		})
	}
}
