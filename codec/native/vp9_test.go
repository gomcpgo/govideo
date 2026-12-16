package native

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/oracle"
)

// vp9SameAsFFmpeg decodes the VP9 stream of a file and holds the pictures
// to ffmpeg's, byte for byte: every decoder of the format gives the same
// samples. The pictures are compared one after another as raw 4:2:0, each
// at its own size. It returns how many packets the stream has and how many
// pictures.
func vp9SameAsFFmpeg(t *testing.T, path string) (packets, pictures int) {
	want := oracle.FFmpegOutput(t, "-i", path, "-map", "0:v:0", "-noautoscale", "-fps_mode", "passthrough",
		"-pix_fmt", "yuv420p", "-f", "rawvideo", "-")
	d := NewVP9Decoder(0)
	at := 0
	// The packets as an IVF file holds them (see vp8Frames).
	list := vp8Frames(t, path)
	for i, p := range list {
		out, err := d.Decode(p, 0)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		for _, tp := range out {
			f, err := tp.Picture.Frame(nil)
			tp.Picture.Release()
			if err != nil {
				t.Fatal(err)
			}
			for _, plane := range [][]byte{f.Y, f.Cb, f.Cr} {
				if at+len(plane) > len(want) {
					t.Fatalf("packet %d: more pictures than ffmpeg decodes (%d)", i, pictures)
				}
				if !bytes.Equal(plane, want[at:at+len(plane)]) {
					t.Fatalf("packet %d (picture %d, %dx%d): not ffmpeg's picture", i, pictures, f.Width, f.Height)
				}
				at += len(plane)
			}
			pictures++
		}
	}
	if at != len(want) {
		t.Fatalf("%d pictures, and ffmpeg decodes %d bytes more", pictures, len(want)-at)
	}
	return len(list), pictures
}

// TestVP9Files holds the decoder to ffmpeg's on the VP9 files of a
// directory, which GOVIDEO_VP9_FILES names. It is run by hand.
func TestVP9Files(t *testing.T) {
	dir := os.Getenv("GOVIDEO_VP9_FILES")
	if dir == "" {
		t.Skip("GOVIDEO_VP9_FILES is not set")
	}
	oracle.Require(t)
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, path := range files {
		vp9 := false
		if out, _, err := oracle.Run("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,profile", "-of", "csv=p=0", path); err == nil {
			vp9 = strings.TrimSpace(string(out)) == "vp9,Profile 0"
		}
		if !vp9 {
			continue
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			packets, pictures := vp9SameAsFFmpeg(t, path)
			t.Logf("%d packets, %d pictures", packets, pictures)
		})
	}
}

// vp9Fixture has ffmpeg's libvpx encode a moving test picture of the given
// size as VP9 and returns the file.
func vp9Fixture(t testing.TB, dir, name, size string, args ...string) string {
	t.Helper()
	oracle.Require(t)
	out := filepath.Join(dir, name+".webm")
	cmd := []string{"-f", "lavfi", "-i", "testsrc2=size=" + size + ":rate=30:duration=1.5", "-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-b:v", "400k"}
	if err := oracle.TryFFmpeg(append(append(cmd, args...), out)...); err != nil {
		oracle.Missing(t, "ffmpeg cannot make %s: %v", name, err)
	}
	return out
}

// TestVP9AgainstFFmpeg holds the decoder to ffmpeg's, byte for byte, on
// streams the libvpx encoder makes with the settings that change what a
// stream has in it.
func TestVP9AgainstFFmpeg(t *testing.T) {
	dir := t.TempDir()
	fixtures := []struct {
		name, size string
		args       []string
	}{
		{name: "default", size: "320x240"},
		{name: "odd_size", size: "175x143"},
		{name: "one_superblock", size: "64x64"},
		{name: "smaller_than_a_block", size: "10x6"},
		// Tiles: the picture in four columns, and in two columns and four
		// rows. The columns are decoded at the same time, and frames that
		// adapt their probabilities need what was counted in all of them.
		{name: "tile_columns", size: "1280x64", args: []string{"-tile-columns", "2"}},
		{name: "tile_columns_adapting", size: "1280x64", args: []string{"-tile-columns", "2", "-frame-parallel", "0"}},
		{name: "tiles_adapting", size: "704x288", args: []string{"-tile-columns", "1", "-tile-rows", "2", "-frame-parallel", "0"}},
		// Frames that are not shown, each in one packet with the shown
		// frame after it, and a stream without any.
		{name: "altref", size: "320x240", args: []string{"-auto-alt-ref", "1", "-lag-in-frames", "16"}},
		{name: "no_altref", size: "320x240", args: []string{"-auto-alt-ref", "0", "-lag-in-frames", "0"}},
		{name: "lossless", size: "320x240", args: []string{"-lossless", "1"}},
		// Frames that do not take their probabilities from the frames
		// before, and frames that adapt them (which the encoder does not
		// do unless it is asked to).
		{name: "resilient", size: "320x240", args: []string{"-error-resilient", "1"}},
		{name: "adapting", size: "320x240", args: []string{"-frame-parallel", "0"}},
		// The encoder's fastest mode, and segments: by the detail of the
		// picture, and to refresh it a part at a time.
		{name: "realtime", size: "320x240", args: []string{"-deadline", "realtime", "-cpu-used", "8"}},
		{name: "segments", size: "320x240", args: []string{"-aq-mode", "1"}},
		{name: "refresh", size: "320x240", args: []string{"-deadline", "realtime", "-cpu-used", "5", "-aq-mode", "3", "-minrate", "400k", "-maxrate", "400k", "-bufsize", "200k"}},
		{name: "sharp", size: "320x240", args: []string{"-sharpness", "5"}},
		{name: "coarse", size: "320x240", args: []string{"-b:v", "40k", "-qmin", "50", "-qmax", "63"}},
		{name: "fine", size: "320x240", args: []string{"-b:v", "4M", "-qmin", "0", "-qmax", "4"}},
		{name: "key_frames", size: "320x240", args: []string{"-g", "4"}},
		{name: "screen", size: "320x240", args: []string{"-tune-content", "screen"}},
		{name: "best", size: "320x240", args: []string{"-deadline", "best", "-cpu-used", "0"}},
		{name: "full_range", size: "320x240", args: []string{"-color_range", "pc"}},
	}
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			if _, pictures := vp9SameAsFFmpeg(t, vp9Fixture(t, dir, fx.name, fx.size, fx.args...)); pictures != 45 {
				t.Errorf("%d pictures, want 45", pictures)
			}
		})
	}
}

// TestVP9Profiles gives the decoder streams of the profiles it does not
// decode: it must say so, and not make pictures of them. A libvpx built
// without high bit depth writes 8 bits whatever it is asked for (the
// ffmpeg of the Intel macOS runner has one), which is no stream of the
// profile.
func TestVP9Profiles(t *testing.T) {
	dir := t.TempDir()
	for name, format := range map[string]string{"profile1": "yuv444p", "profile2": "yuv420p10le", "profile3": "yuv444p10le"} {
		t.Run(name, func(t *testing.T) {
			path := vp9Fixture(t, dir, name, "64x64", "-pix_fmt", format)
			if got := oracle.FFprobe(t, path).Streams[0].PixFmt; got != format {
				t.Skipf("this ffmpeg's libvpx-vp9 wrote %s for %s", got, format)
			}
			packets := vp8Frames(t, path)
			d := NewVP9Decoder(0)
			if out, err := d.Decode(packets[0], 0); !errors.Is(err, ErrVP9Profile) || len(out) != 0 {
				t.Errorf("%d pictures and %v, want ErrVP9Profile", len(out), err)
			}
		})
	}
}

// BenchmarkVP9Decode times the decoding of a 720p stream, with the copy of
// each picture into a frame.
func BenchmarkVP9Decode(b *testing.B) {
	for _, c := range []struct{ name, rate string }{{"720p_1M", "1M"}, {"720p_6M", "6M"}} {
		b.Run(c.name, func(b *testing.B) {
			packets := vp8Frames(b, vp9Fixture(b, b.TempDir(), c.name, "1280x720", "-b:v", c.rate, "-deadline", "realtime", "-cpu-used", "6"))
			var frame *codec.VideoFrame
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d := NewVP9Decoder(0)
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
