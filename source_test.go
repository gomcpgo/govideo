package govideo

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gomcpgo/govideo/codec/oscodec"
	"github.com/gomcpgo/govideo/internal/oracle"
	"github.com/gomcpgo/govideo/videoprobe"
)

// TestSeekSync checks that a trim starts decoding at the keyframe before the
// cut, not at the start of the file, and that Matroska and MP4 agree on which
// keyframe that is. The pictures themselves are checked by TestDecodeOS.
func TestSeekSync(t *testing.T) {
	oracle.Require(t)
	dir := t.TempDir()
	// Keyframes every half second, B-frames in between.
	enc := []string{"-f", "lavfi", "-i", "testsrc2=d=3:s=320x240:r=30",
		"-c:v", "libx264", "-preset", "veryfast", "-g", "15", "-bf", "3", "-pix_fmt", "yuv420p"}
	const cut = 1700 * time.Millisecond
	got := map[string]time.Duration{}
	for _, name := range []string{"gop.mp4", "gop.mkv", "gop.webm", "gop.ts", "gop.m2ts"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name)
			args := append(append([]string(nil), enc...), path)
			if name == "gop.webm" {
				// What browsers write: no Cues, unknown sizes.
				args = []string{"-f", "lavfi", "-i", "testsrc2=d=3:s=320x240:r=30",
					"-c:v", "libvpx", "-g", "15", "-deadline", "realtime", "-live", "1", path}
			}
			if err := oracle.TryFFmpeg(args...); err != nil {
				oracle.Missing(t, "the oracle cannot make this fixture: %v", err)
			}
			m, err := openMedia(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer m.close()
			rd, err := m.reader(context.Background(), m.stream(videoprobe.Video))
			if err != nil {
				t.Fatal(err)
			}
			rd.(syncSeeker).seekSync(cut)
			p, err := rd.next()
			if err != nil {
				t.Fatal(err)
			}
			if !p.sync || p.pts > cut || p.pts < time.Second {
				t.Errorf("reading starts at %v (sync %v), want the keyframe at 1.5s", p.pts, p.sync)
			}
			t.Logf("reading starts at %v", p.pts)
			got[name] = p.pts
		})
	}
	if a, b := got["gop.mp4"], got["gop.mkv"]; a != 0 && b != 0 && (a-b > time.Millisecond || b-a > time.Millisecond) {
		t.Errorf("MP4 seeks to %v, Matroska to %v", a, b)
	}
}

// TestVideoStreamSteadyState checks that showing frame after frame of an
// inter-frame stream allocates nothing of the size of a picture: decoded
// pictures stay in the decoder and are copied into frames the stream reuses.
func TestVideoStreamSteadyState(t *testing.T) {
	if !BuildInfo().OSBackend {
		t.Skip("no operating-system codec backend on this platform")
	}
	const w, h, fps, count = 1280, 720, 30, 60
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "card.mp4")
	tl := NewTimeline(Canvas{Width: w, Height: h, FrameRate: R(fps, 1)})
	tl.AddGenerated(count*time.Second/fps, GenerateOptions{Pattern: PatternTestCard})
	if err := tl.Export(ctx, path, ExportOptions{Profile: ProfileCompatible}); err != nil {
		t.Fatal(err)
	}
	m, err := openMedia(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	// The decode is run again if the system decoder fails on a virtual
	// machine (retryOnVM); what it measures is checked afterwards.
	var (
		perFrame      uint64
		held, unfreed int64
		idle, frames  int
	)
	err = retryOnVM(t, func() error {
		decs := &videoDecoders{}
		defer decs.close()
		before := oscodec.VideoDecoderStats().Pictures
		v, err := openVideo(ctx, m, m.stream(videoprobe.Video), 0, 0, DeinterlaceAuto, decs)
		if err != nil {
			return err
		}
		defer v.close()
		show := func(from, to int) error {
			for n := from; n < to; n++ {
				f, seq, err := v.frameAt(time.Duration(n) * time.Second / fps)
				if err != nil {
					return err
				}
				if seq != int64(n)+1 || f.Width != w || f.Height != h {
					return fmt.Errorf("frame %d: sequence %d, %dx%d", n, seq, f.Width, f.Height)
				}
			}
			return nil
		}
		if err := show(0, 20); err != nil { // the look-ahead fills and the frames are allocated
			return err
		}
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		if err := show(20, count); err != nil {
			return err
		}
		runtime.ReadMemStats(&m1)
		perFrame = (m1.TotalAlloc - m0.TotalAlloc) / (count - 20)
		held = oscodec.VideoDecoderStats().Pictures - before
		v.close()
		unfreed = oscodec.VideoDecoderStats().Pictures - before
		idle, frames = len(decs.idle), len(decs.frames)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bytes allocated per frame shown; a frame is %d bytes", perFrame, w*h*3/2)
	if perFrame > w*h*3/2/8 {
		t.Errorf("%d bytes allocated per frame shown: pictures are not being reused", perFrame)
	}
	// The decoder holds no more pictures than the stream is looking at.
	if held > 4 {
		t.Errorf("%d pictures held at the end of the stream", held)
	}
	if unfreed != 0 {
		t.Errorf("%d pictures not released by close", unfreed)
	}
	if idle != 1 || frames != 1 {
		t.Errorf("close left %d decoders and %d frames for the next clip, want 1 and 1", idle, frames)
	}
}

// TestAudioSeek checks that a stream opened partway through its source
// gives the samples a stream read from the start gives there, and gets them
// without decoding what comes before. The signal is a rising tone in each
// channel, so a shift of a sample shows; the Matroska file's timestamps are
// whole milliseconds, which no packet of 1024 samples starts on.
func TestAudioSeek(t *testing.T) {
	oracle.Require(t)
	const opusSeekTol = 1e-2
	ctx := context.Background()
	dir := t.TempDir()
	const length = 20
	tone := []string{"-f", "lavfi", "-i", "aevalsrc=0.4*sin(2*PI*(200+60*t)*t)|0.4*sin(2*PI*(300+45*t)*t):d=20:s=44100"}
	picture := []string{"-f", "lavfi", "-i", "testsrc2=d=20:s=160x120:r=10"}
	// Noise substitution is left out of the AAC: the noise a decoder makes
	// up depends on everything it has decoded.
	aac := []string{"-c:a", "aac", "-aac_pns", "0", "-b:a", "128k"}
	for _, c := range []struct {
		name string
		args []string
		os   bool // needs the system decoder
		// tol is how far a sample may be from the stream read from the
		// start, where that is not the 1e-4 of the decoders that come to the
		// same samples.
		tol float64
	}{
		{name: "lc.m4a", args: append(tone, aac...), os: true},
		{name: "lc.mkv", args: append(tone, aac...), os: true},
		{name: "lc.ts", args: append(tone, aac...), os: true},
		{name: "lc48.m2ts", args: append(append(picture, tone...), append(aac, "-ar", "48000", "-c:v", "libx264", "-pix_fmt", "yuv420p")...), os: true},
		{name: "lc48.mp4", args: append(append(picture, tone...), append(aac, "-ar", "48000", "-c:v", "mjpeg")...), os: true},
		{name: "lc22.m4a", args: append(tone, append(aac, "-ar", "22050", "-b:a", "64k")...), os: true},
		{name: "he.m4a", args: append(tone, "-c:a", "aac_at", "-profile:a", "4", "-b:a", "64k"), os: true},
		{name: "he.mkv", args: append(tone, "-c:a", "aac_at", "-profile:a", "4", "-b:a", "64k"), os: true},
		{name: "pcm.wav", args: tone},
		{name: "pcm.mov", args: append(tone, "-c:a", "pcm_s16le")},
		{name: "pcm48.mov", args: append(tone, "-c:a", "pcm_s24be", "-ar", "48000")},
		{name: "pcm.avi", args: append(append(picture, tone...), "-c:v", "mjpeg", "-c:a", "pcm_s16le")},
		// MP3 frames keep their audio data in the frames before them, the
		// more the lower the bit rate: the run-in has to reach that far.
		{name: "cbr.mp3", args: append(tone, "-c:a", "libmp3lame", "-b:a", "128k")},
		{name: "vbr.mp3", args: append(tone, "-c:a", "libmp3lame", "-q:a", "6")},
		{name: "noheader.mp3", args: append(tone, "-c:a", "libmp3lame", "-b:a", "48k", "-ac", "1", "-write_xing", "0")},
		{name: "mono24.mp3", args: append(tone, "-c:a", "libmp3lame", "-b:a", "16k", "-ac", "1", "-ar", "24000")},
		{name: "stereo22.mp3", args: append(tone, "-c:a", "libmp3lame", "-b:a", "32k", "-ar", "22050")},
		{name: "mp3.mp4", args: append(tone, "-c:a", "libmp3lame", "-b:a", "64k")},
		{name: "mp3.mkv", args: append(tone, "-c:a", "libmp3lame", "-b:a", "64k")},
		{name: "mp3.mov", args: append(append(picture, tone...), "-c:v", "mjpeg", "-c:a", "libmp3lame", "-b:a", "96k")},
		// A FLAC frame stands alone, and a bare file has no index: a frame
		// is found by its number.
		{name: "s16.flac", args: append(tone, "-c:a", "flac")},
		{name: "s24.flac", args: append(tone, "-c:a", "flac", "-sample_fmt", "s32", "-ar", "96000")},
		{name: "small_blocks.flac", args: append(tone, "-c:a", "flac", "-frame_size", "256", "-ac", "1")},
		{name: "large_blocks.flac", args: append(tone, "-c:a", "flac", "-frame_size", "16384")},
		{name: "flac.mp4", args: append(append(picture, tone...), "-c:v", "mjpeg", "-c:a", "flac", "-strict", "-2")},
		{name: "flac.mkv", args: append(tone, "-c:a", "flac")},
		// An Opus decoder that starts inside a stream comes to the samples
		// of one that read all of it over the run-in, a second: to the same
		// samples in all of these but the speech layer's 60 ms packets,
		// where a tone that never pauses stays off however long the run-in
		// (opusRunIn): by 0.006 in the stream an arm64 encoder makes of it,
		// and by 0.011 in the one the x86-64 encoder of the Intel macOS
		// runner makes. That fixture is allowed 0.03; a stream placed one
		// sample off would differ by 0.08 and 0.12 at the two late cuts.
		{name: "voice.opus", args: append(tone, "-c:a", "libopus", "-application", "voip", "-b:a", "24k", "-ar", "16000"), tol: opusSeekTol},
		{name: "music.opus", args: append(tone, "-c:a", "libopus", "-b:a", "96k"), tol: opusSeekTol},
		{name: "hybrid.opus", args: append(tone, "-c:a", "libopus", "-application", "voip", "-b:a", "40k"), tol: opusSeekTol},
		{name: "short_frames.opus", args: append(tone, "-c:a", "libopus", "-application", "lowdelay", "-frame_duration", "2.5", "-b:a", "128k"), tol: opusSeekTol},
		{name: "long_frames.opus", args: append(tone, "-c:a", "libopus", "-application", "voip", "-frame_duration", "60", "-b:a", "20k", "-ar", "16000", "-ac", "1"), tol: 3e-2},
		{name: "opus.webm", args: append(tone, "-c:a", "libopus", "-b:a", "64k"), tol: opusSeekTol},
		{name: "opus.mkv", args: append(append(picture, tone...), "-c:v", "mjpeg", "-c:a", "libopus", "-b:a", "64k"), tol: opusSeekTol},
		{name: "opus.mp4", args: append(tone, "-c:a", "libopus", "-b:a", "64k"), tol: opusSeekTol},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.os && !BuildInfo().OSBackend {
				t.Skip("no operating-system codec backend on this platform")
			}
			path := filepath.Join(dir, c.name)
			if err := oracle.TryFFmpeg(append(append([]string(nil), c.args...), path)...); err != nil {
				if slices.Contains(c.args, "aac_at") && strings.Contains(err.Error(), "Unknown encoder") {
					t.Skip("this ffmpeg has no aac_at encoder") // AudioToolbox's, which only a macOS build has
				}
				oracle.Missing(t, "the oracle cannot make this fixture: %v", err)
			}
			m, err := openMedia(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer m.close()
			as := m.stream(videoprobe.Audio)
			// read returns n sample frames from the place at into the stream,
			// reached by cutting there or by reading up to it.
			read := func(cut, at time.Duration, n int) ([]float32, *audioStream) {
				a, err := openAudio(ctx, m, as, cut)
				if err != nil {
					t.Fatal(err)
				}
				defer a.close()
				buf := make([]float32, 2*(int(durToFrames(at-cut))+n))
				got, err := a.read(buf)
				if err != nil {
					t.Fatal(err)
				}
				return buf[2*(got-min(got, n)) : 2*got], a
			}
			const n = outRate / 2
			for _, cut := range []time.Duration{50 * time.Millisecond, 3210 * time.Millisecond, 11 * time.Second, 17537100 * time.Microsecond} {
				whole, all := read(0, cut, n)
				part, a := read(cut, cut, n)
				if len(whole) != 2*n || len(part) != 2*n {
					t.Fatalf("cut at %v: %d samples read from the start, %d from the cut, want %d", cut, len(whole)/2, len(part)/2, n)
				}
				worst, at := 0.0, 0
				for i := range whole {
					if d := math.Abs(float64(whole[i] - part[i])); d > worst {
						worst, at = d, i/2
					}
				}
				tol := 1e-4
				if c.tol != 0 {
					tol = c.tol
				}
				if worst > tol {
					t.Errorf("cut at %v: sample %d differs by %.5f from the stream read from the start", cut, at, worst)
				}
				// A cut well into the file must not cost what the file before
				// it does. (Matroska audio starts at a Cluster, up to five
				// seconds back in what the oracle writes.)
				if cut >= 10*time.Second {
					if !a.seeked || a.decoded*3 > all.decoded {
						t.Errorf("cut at %v: %d packets decoded (seeked: %v); %d when read from the start", cut, a.decoded, a.seeked, all.decoded)
					}
				}
				t.Logf("cut at %v: %d packets decoded, %d from the start; largest difference %.1e", cut, a.decoded, all.decoded, worst)
			}
		})
	}
}

// TestHEIFCodec checks which codec a HEIF file is taken to hold, by the
// brands it states: an AVIF brand anywhere among them is AV1, and anything
// else, a file too short to say included, is HEVC.
func TestHEIFCodec(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic", "heic"},
		{"\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf", "avif"},
		{"\x00\x00\x00\x1cftypmif1\x00\x00\x00\x00mif1avifmiaf", "avif"},
		{"\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1avis", "avif"},
		// The version of the major brand is not a brand.
		{"\x00\x00\x00\x18ftypheicavifmif1heic", "heic"},
		// A brand past the end of the box is not the file's.
		{"\x00\x00\x00\x14ftypheic\x00\x00\x00\x00mif1avif", "heic"},
		{"\x00\x00\x00\x18ftypavif", "avif"},
		{"\xff\xff\xff\xffftypheic\x00\x00\x00\x00avif", "avif"},
		{"\x00\x00\x00\x00ftypheic\x00\x00\x00\x00avif", "heic"},
		{"", "heic"},
		{"\x00\x00\x00\x18ftyp", "heic"},
	} {
		if got := heifCodec([]byte(c.file)); got != c.want {
			t.Errorf("heifCodec(%q) = %q, want %q", c.file, got, c.want)
		}
	}
}

// FuzzHEIFCodec checks that no file makes the reading of its brands go
// outside it.
func FuzzHEIFCodec(f *testing.F) {
	f.Add([]byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf"))
	f.Add([]byte("\xff\xff\xff\xffftypheic\x00\x00\x00\x00avi"))
	f.Add([]byte("\x00\x00\x00\x08ftyp"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if got := heifCodec(data); got != "heic" && got != "avif" {
			t.Fatalf("heifCodec = %q", got)
		}
	})
}
