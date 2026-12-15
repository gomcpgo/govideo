package native

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/oracle"
)

// vp8Frames returns the frames of the first video stream of a file, taken
// out of it by ffmpeg without decoding, as an IVF file holds them.
func vp8Frames(t testing.TB, path string) [][]byte {
	data := oracle.FFmpegOutput(t, "-i", path, "-map", "0:v:0", "-c:v", "copy", "-f", "ivf", "-")
	if len(data) < 32 {
		t.Fatalf("%s: no frames", path)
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

// sameAsFFmpeg decodes the VP8 stream of a file and holds the pictures to
// ffmpeg's, byte for byte: every decoder of the format gives the same
// samples. The pictures are compared one after another as raw 4:2:0, each
// at its own size, so a stream that changes size is compared too. It
// returns how many frames the stream has and how many of them are shown.
func sameAsFFmpeg(t *testing.T, path string) (frames, pictures int) {
	want := oracle.FFmpegOutput(t, "-i", path, "-map", "0:v:0", "-noautoscale", "-fps_mode", "passthrough",
		"-pix_fmt", "yuv420p", "-f", "rawvideo", "-")
	d := NewVP8Decoder(0)
	at := 0
	packets := vp8Frames(t, path)
	for i, p := range packets {
		out, err := d.Decode(p, 0)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		for _, tp := range out {
			f, err := tp.Picture.Frame(nil)
			tp.Picture.Release()
			if err != nil {
				t.Fatal(err)
			}
			for _, plane := range [][]byte{f.Y, f.Cb, f.Cr} {
				if at+len(plane) > len(want) {
					t.Fatalf("frame %d: more pictures than ffmpeg decodes (%d)", i, pictures)
				}
				if !bytes.Equal(plane, want[at:at+len(plane)]) {
					t.Fatalf("frame %d (picture %d, %dx%d): not ffmpeg's picture", i, pictures, f.Width, f.Height)
				}
				at += len(plane)
			}
			pictures++
		}
	}
	if at != len(want) {
		t.Fatalf("%d pictures, and ffmpeg decodes %d bytes more", pictures, len(want)-at)
	}
	return len(packets), pictures
}

// vp8Fixture has ffmpeg's libvpx encode a moving test picture of the given
// size and returns the file. With twoPass the encoder reads the pictures
// twice, which is when it makes frames that are not shown.
func vp8Fixture(t testing.TB, dir, name, size string, twoPass bool, args ...string) string {
	t.Helper()
	oracle.Require(t)
	out := filepath.Join(dir, name+".webm")
	// The source has its length: an encoder stopped by a count of frames
	// was seen to leave the log of its first pass without its end (libvpx
	// 1.14 on a Linux arm64 runner).
	cmd := []string{"-f", "lavfi", "-i", "testsrc2=size=" + size + ":rate=30:duration=1.5", "-pix_fmt", "yuv420p", "-c:v", "libvpx", "-b:v", "400k"}
	cmd = append(cmd, args...)
	var err error
	if twoPass {
		log := filepath.Join(dir, name)
		if err = oracle.TryFFmpeg(append(cmd[:len(cmd):len(cmd)], "-pass", "1", "-passlogfile", log, "-f", "null", "-")...); err == nil {
			cmd = append(cmd, "-pass", "2", "-passlogfile", log)
		}
	}
	if err == nil {
		err = oracle.TryFFmpeg(append(cmd, out)...)
	}
	if err != nil {
		oracle.Missing(t, "ffmpeg cannot make %s: %v", name, err)
	}
	return out
}

// TestVP8AgainstFFmpeg holds the decoder to ffmpeg's, byte for byte, on
// streams the libvpx encoder makes with the settings that change what a
// stream has in it.
func TestVP8AgainstFFmpeg(t *testing.T) {
	dir := t.TempDir()
	fixtures := []struct {
		name, size string
		args       []string
		hidden     bool // made in two passes, for frames that are not shown
	}{
		{name: "default", size: "320x240"},
		{name: "odd_size", size: "175x143"},
		{name: "one_macroblock", size: "16x16"},
		{name: "smaller_than_a_macroblock", size: "6x10"},
		{name: "wide", size: "1280x64"},
		// Frames that are not shown, which later ones are predicted from.
		{name: "altref", size: "320x240", args: []string{"-auto-alt-ref", "1", "-lag-in-frames", "16"}, hidden: true},
		// Eight partitions of coefficients.
		{name: "partitions", size: "320x240", args: []string{"-slices", "8"}},
		{name: "resilient", size: "320x240", args: []string{"-error-resilient", "1"}},
		// The encoder's fastest mode, and with it segments: it refreshes
		// the picture a part at a time.
		{name: "realtime", size: "320x240", args: []string{"-deadline", "realtime", "-cpu-used", "8"}},
		{name: "segments", size: "320x240", args: []string{"-deadline", "realtime", "-cpu-used", "4", "-error-resilient", "1", "-minrate", "400k", "-maxrate", "400k", "-bufsize", "200k"}},
		// The other versions of the format: the simple loop filter and
		// the two-tap filter between samples, and whole-sample vectors.
		{name: "version1", size: "320x240", args: []string{"-profile:v", "1"}},
		{name: "version2", size: "320x240", args: []string{"-profile:v", "2"}},
		{name: "version3", size: "320x240", args: []string{"-profile:v", "3"}},
		{name: "sharp", size: "320x240", args: []string{"-sharpness", "6"}},
		{name: "coarse", size: "320x240", args: []string{"-b:v", "40k", "-qmin", "50", "-qmax", "63"}},
		{name: "fine", size: "320x240", args: []string{"-b:v", "4M", "-qmin", "0", "-qmax", "4"}},
		{name: "key_frames", size: "320x240", args: []string{"-g", "4"}},
		{name: "best", size: "320x240", args: []string{"-deadline", "best", "-cpu-used", "0"}},
	}
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			frames, pictures := sameAsFFmpeg(t, vp8Fixture(t, dir, fx.name, fx.size, fx.hidden, fx.args...))
			if pictures != 45 {
				t.Errorf("%d pictures, want 45", pictures)
			}
			if fx.hidden && frames == pictures {
				// Whether it makes one is the encoder's choice, and the
				// test vectors and internal/vp8's own tests have them.
				t.Log("the encoder made no frame that is not shown")
			}
		})
	}
}

// TestVP8StartsBetweenKeyFrames gives the decoder a stream without its
// first frame: nothing is shown until the next key frame, and from there
// the pictures are those of the whole stream.
func TestVP8StartsBetweenKeyFrames(t *testing.T) {
	path := vp8Fixture(t, t.TempDir(), "keys", "160x120", false, "-g", "10")
	packets := vp8Frames(t, path)
	whole, cut := NewVP8Decoder(0), NewVP8Decoder(0)
	pictures := 0
	for i, p := range packets {
		want, err := whole.Decode(p, 0)
		if err != nil || len(want) != 1 {
			t.Fatalf("frame %d: %d pictures, %v", i, len(want), err)
		}
		a, _ := want[0].Picture.Frame(nil)
		want[0].Picture.Release()
		if i == 0 {
			continue
		}
		got, err := cut.Decode(p, 0)
		if err != nil {
			t.Fatalf("frame %d of the stream without its first: %v", i, err)
		}
		if i < 10 {
			if len(got) != 0 {
				t.Fatalf("frame %d: a picture before any key frame", i)
			}
			continue
		}
		if len(got) != 1 {
			t.Fatalf("frame %d: no picture after a key frame", i)
		}
		b, _ := got[0].Picture.Frame(nil)
		got[0].Picture.Release()
		if !bytes.Equal(a.Y, b.Y) || !bytes.Equal(a.Cb, b.Cb) || !bytes.Equal(a.Cr, b.Cr) {
			t.Fatalf("frame %d: not the picture of the whole stream", i)
		}
		pictures++
	}
	if pictures != 35 {
		t.Errorf("%d pictures after the first key frame, want 35", pictures)
	}
}

// TestVP8Files holds the decoder to ffmpeg's on the VP8 files of a
// directory, which GOVIDEO_VP8_FILES names. It is run by hand.
func TestVP8Files(t *testing.T) {
	dir := os.Getenv("GOVIDEO_VP8_FILES")
	if dir == "" {
		t.Skip("GOVIDEO_VP8_FILES is not set")
	}
	oracle.Require(t)
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, path := range files {
		vp8 := false
		if out, _, err := oracle.Run("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name", "-of", "csv=p=0", path); err == nil {
			vp8 = strings.TrimSpace(string(out)) == "vp8"
		}
		if !vp8 {
			continue
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			frames, pictures := sameAsFFmpeg(t, path)
			t.Logf("%d frames, %d pictures", frames, pictures)
		})
	}
}

// BenchmarkVP8Decode times the decoding of a 720p stream, with the copy of
// each picture into a frame.
func BenchmarkVP8Decode(b *testing.B) {
	for _, c := range []struct{ name, rate string }{{"720p_1M", "1M"}, {"720p_6M", "6M"}} {
		b.Run(c.name, func(b *testing.B) {
			packets := vp8Frames(b, vp8Fixture(b, b.TempDir(), c.name, "1280x720", false, "-b:v", c.rate, "-deadline", "realtime", "-cpu-used", "4"))
			var frame *codec.VideoFrame
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d := NewVP8Decoder(0)
				for _, p := range packets {
					out, err := d.Decode(p, 0)
					if err != nil {
						b.Fatal(err)
					}
					for _, tp := range out {
						frame, _ = tp.Picture.Frame(frame)
						tp.Picture.Release()
					}
				}
			}
			b.ReportMetric(float64(b.N*len(packets))/b.Elapsed().Seconds(), "frames/s")
		})
	}
}
