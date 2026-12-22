package videoprobe_test

import (
	"context"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gomcpgo/govideo/internal/oracle"
	"github.com/gomcpgo/govideo/videoprobe"
)

const (
	vsrc = "testsrc2=d=2:s=320x240:r=25"
	asrc = "sine=f=440:d=2:r=48000"
)

type fixture struct {
	name string
	args []string // ffmpeg arguments, output path appended
	opt  bool     // optional: skip if ffmpeg cannot build it
	// expectations beyond the oracle comparison
	hdr   string
	frag  bool
	noDur bool // ffprobe reports no duration (live WebM)
	// decoded marks a bare MP3, whose duration is compared with the length
	// ffmpeg decodes it to, not with ffprobe's. ffprobe estimates a file of
	// variable rate with no Xing header from its bit rate, and its duration
	// of a file with a header depends on its version: 8.0 and later leave
	// out the encoder's delay and padding that the header states, 6.1
	// counts them in (2.088 s for two seconds at 16 kHz).
	decoded bool
	// from names an earlier fixture whose streams this one is a copy of,
	// made with "-c copy" before args.
	from string
}

func lavfi(v, a string) []string {
	var out []string
	if v != "" {
		out = append(out, "-f", "lavfi", "-i", v)
	}
	if a != "" {
		out = append(out, "-f", "lavfi", "-i", a)
	}
	return out
}

func cat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

var fixtures = []fixture{
	{name: "h264_aac.mp4", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "+faststart"})},
	{name: "h264_nofast.mp4", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac"})},
	{name: "h264_main_ntsc.mov", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=30000/1001", asrc), []string{"-c:v", "libx264", "-profile:v", "main", "-pix_fmt", "yuv420p", "-c:a", "pcm_s16le"})},
	{name: "h264_odd_sar.mp4", args: cat(lavfi("testsrc2=d=2:s=322x242:r=24", ""), []string{"-vf", "setsar=4/3", "-c:v", "libx264", "-pix_fmt", "yuv420p"})},
	{name: "h264_frag.mp4", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "+frag_keyframe+empty_moov+default_base_moof"}), frag: true},
	{name: "h264_frag_legacy.mp4", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-g", "10", "-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "+frag_keyframe"}), frag: true},
	{name: "h264_high10_interlaced.mp4", args: cat(lavfi("testsrc2=d=2:s=720x576:r=25", ""), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p10le", "-flags", "+ildct+ilme", "-x264opts", "tff=1"})},
	{name: "h264_422.mov", args: cat(lavfi(vsrc, ""), []string{"-c:v", "libx264", "-pix_fmt", "yuv422p10le"})},
	{name: "h264_vt.mov", args: cat(lavfi("testsrc2=d=2:s=1920x1080:r=30", asrc), []string{"-c:v", "h264_videotoolbox", "-b:v", "4M", "-c:a", "aac_at"}), opt: true},
	{name: "hevc_main.mp4", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx265", "-pix_fmt", "yuv420p", "-tag:v", "hvc1", "-c:a", "aac"})},
	{name: "hevc_hlg.mov", args: cat(lavfi("testsrc2=d=2:s=1920x1080:r=30", ""), []string{"-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-tag:v", "hvc1",
		"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc", "-color_range", "tv",
		"-x265-params", "colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc:range=limited"}), hdr: "hlg"},
	{name: "hevc_pq.mp4", args: cat(lavfi(vsrc, ""), []string{"-c:v", "libx265", "-pix_fmt", "yuv420p10le",
		"-x265-params", "colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc"}), hdr: "pq"},
	{name: "hevc_vt_hlg.mov", args: cat(lavfi("testsrc2=d=2:s=1920x1080:r=30", ""), []string{"-c:v", "hevc_videotoolbox", "-profile:v", "main10", "-pix_fmt", "p010le", "-b:v", "6M", "-tag:v", "hvc1",
		"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc"}), opt: true},
	// Streams of the hardware encoders a Windows machine may have (NVIDIA
	// through NVENC, Intel through Quick Sync) and of Media Foundation's own
	// encoder: other parameter sets, SEI and reference structures than libx264
	// and libx265 write. They are made only where the machine has the device
	// and a driver this ffmpeg accepts (NVENC in ffmpeg 9.1: NVIDIA driver
	// 610.00 or later), and are skipped elsewhere.
	{name: "h264_nvenc.mp4", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=30", asrc), []string{"-c:v", "h264_nvenc", "-b:v", "2M", "-bf", "2", "-pix_fmt", "yuv420p", "-c:a", "aac"}), opt: true},
	{name: "h264_qsv.mp4", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=30", asrc), []string{"-c:v", "h264_qsv", "-b:v", "2M", "-pix_fmt", "nv12", "-c:a", "aac"}), opt: true},
	{name: "h264_mf.mp4", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=30", asrc), []string{"-c:v", "h264_mf", "-b:v", "2M", "-pix_fmt", "nv12", "-c:a", "aac"}), opt: true},
	{name: "hevc_nvenc_hlg.mp4", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=30", ""), []string{"-vf", "setparams=color_primaries=bt2020:color_trc=arib-std-b67:colorspace=bt2020nc:range=tv",
		"-c:v", "hevc_nvenc", "-profile:v", "main10", "-pix_fmt", "p010le", "-b:v", "3M", "-tag:v", "hvc1"}), opt: true, hdr: "hlg"},
	{name: "hevc_qsv.mkv", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=30", asrc), []string{"-c:v", "hevc_qsv", "-b:v", "2M", "-pix_fmt", "nv12", "-c:a", "aac"}), opt: true},
	{name: "av1_opus.mp4", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libsvtav1", "-preset", "12", "-c:a", "libopus"})},
	{name: "av1_10bit.mkv", args: cat(lavfi(vsrc, ""), []string{"-c:v", "libsvtav1", "-preset", "12", "-pix_fmt", "yuv420p10le"})},
	{name: "vp9_opus.webm", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libvpx-vp9", "-b:v", "300k", "-cpu-used", "8", "-c:a", "libopus"})},
	{name: "vp8_opus.webm", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libvpx", "-b:v", "300k", "-c:a", "libopus"})},
	{name: "vp9_live.webm", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libvpx-vp9", "-b:v", "300k", "-cpu-used", "8", "-c:a", "libopus", "-f", "webm", "-live", "1"}), noDur: true},
	{name: "vp9.mp4", args: cat(lavfi(vsrc, ""), []string{"-c:v", "libvpx-vp9", "-b:v", "300k", "-cpu-used", "8"})},
	{name: "h264_flac.mkv", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "flac"})},
	{name: "h264_mp3.mkv", args: cat(lavfi(vsrc, "sine=f=440:d=2:r=44100"), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "libmp3lame"})},
	{name: "mjpeg_pcm.mov", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "mjpeg", "-q:v", "5", "-c:a", "pcm_s16le"})},
	{name: "pcm24.mov", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s24le", "-ac", "2"})},
	{name: "flac.mp4", args: cat(lavfi("", "sine=f=440:d=2:r=44100"), []string{"-c:a", "flac", "-strict", "-2"})},
	{name: "mp3.mp4", args: cat(lavfi("", "sine=f=440:d=2:r=44100"), []string{"-c:a", "libmp3lame", "-ac", "2"})},
	{name: "aac_51.m4a", args: cat(lavfi("", asrc), []string{"-c:a", "aac", "-ac", "6"})},
	{name: "audio.wav", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-ac", "2"})},
	{name: "mjpeg_pcm.avi", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "mjpeg", "-q:v", "5", "-c:a", "pcm_s16le"})},
	{name: "mjpeg_pcm_u8.avi", args: cat(lavfi(vsrc, "sine=f=440:d=2:r=11025"), []string{"-c:v", "mjpeg", "-q:v", "5", "-c:a", "pcm_u8", "-ac", "1"})},
	{name: "mjpeg_ntsc_f32.avi", args: cat(lavfi("testsrc2=d=2:s=640x360:r=30000/1001", "sine=f=440:d=2:r=44100"), []string{"-c:v", "mjpeg", "-q:v", "5", "-c:a", "pcm_f32le", "-ac", "2"})},
	{name: "cbr.mp3", args: cat(lavfi("", "sine=f=440:d=2:r=44100"), []string{"-c:a", "libmp3lame", "-b:a", "128k", "-ac", "2"}), decoded: true},
	{name: "vbr.mp3", args: cat(lavfi("", "sine=f=440:d=3:r=48000"), []string{"-c:a", "libmp3lame", "-q:a", "4", "-ac", "2"}), decoded: true},
	{name: "bare.mp3", args: cat(lavfi("", "sine=f=440:d=2:r=44100"), []string{"-c:a", "libmp3lame", "-b:a", "64k", "-ac", "1", "-id3v2_version", "0", "-write_xing", "0"}), decoded: true},
	{name: "bare_vbr.mp3", args: cat(lavfi("", "sine=f=440:d=3:r=32000"), []string{"-c:a", "libmp3lame", "-q:a", "6", "-write_xing", "0", "-write_id3v1", "1"}), decoded: true},
	{name: "mono16k.mp3", args: cat(lavfi("", "sine=f=440:d=2:r=16000"), []string{"-c:a", "libmp3lame", "-q:a", "4", "-ac", "1"}), decoded: true},
	{name: "8k.mp3", args: cat(lavfi("", "sine=f=440:d=2:r=8000"), []string{"-c:a", "libmp3lame", "-b:a", "16k", "-ac", "1", "-metadata", "title=a title"}), decoded: true},
	// A stream that ffmpeg copied from a file without a header gets one
	// that states no delay, and ffmpeg takes the decoder's own off its
	// start all the same.
	{name: "copied.mp3", from: "bare.mp3", decoded: true},
	{name: "mono.flac", args: cat(lavfi("", asrc), []string{"-c:a", "flac"})},
	{name: "stereo.flac", args: cat(lavfi("", "sine=f=440:d=3:r=44100"), []string{"-c:a", "flac", "-ac", "2", "-metadata", "title=a title"})},
	{name: "s24_51.flac", args: cat(lavfi("", "sine=f=440:d=2:r=96000"), []string{"-c:a", "flac", "-sample_fmt", "s32", "-ac", "6"})},
	{name: "61.flac", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=6.1|FL=c0"})},
	{name: "61back.flac", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=6.1(back)|FL=c0"})},
	{name: "61.wav", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=6.1|FL=c0"})},
	{name: "61back.wav", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=6.1(back)|FL=c0"})},
	{name: "61back.avi", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "mjpeg", "-q:v", "5", "-c:a", "pcm_s16le", "-af", "pan=6.1(back)|FL=c0"})},
	{name: "quad.wav", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=quad|FL=c0"})},
	{name: "40.wav", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=4.0|FL=c0"})},
	{name: "31.wav", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=3.1|FL=c0"})},
	{name: "40.avi", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "mjpeg", "-q:v", "5", "-c:a", "pcm_s16le", "-af", "pan=4.0|FL=c0"})},
	{name: "quad.flac", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=quad|FL=c0"})},
	{name: "40.flac", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=4.0|FL=c0"})},
	{name: "31.flac", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=3.1|FL=c0"})},
	// Matroska keeps a FLAC stream's tags in its codec private data, and
	// QuickTime states the speakers of PCM in the chan atom.
	{name: "61back_flac.mka", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=6.1(back)|FL=c0"})},
	{name: "40_flac.mka", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=4.0|FL=c0"})},
	{name: "31_flac.mka", args: cat(lavfi("", asrc), []string{"-c:a", "flac", "-af", "pan=3.1|FL=c0"})},
	{name: "61back_pcm.mov", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=6.1(back)|FL=c0"})},
	{name: "40_pcm.mov", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=4.0|FL=c0"})},
	{name: "31_pcm.mov", args: cat(lavfi("", asrc), []string{"-c:a", "pcm_s16le", "-af", "pan=3.1|FL=c0"})},
	{name: "aac_quad.m4a", args: cat(lavfi("", asrc), []string{"-c:a", "aac", "-af", "pan=quad|FL=c0"})},
	{name: "aac_40.m4a", args: cat(lavfi("", asrc), []string{"-c:a", "aac", "-af", "pan=4.0|FL=c0"})},
	{name: "aac_31.m4a", args: cat(lavfi("", asrc), []string{"-c:a", "aac", "-af", "pan=3.1|FL=c0"})},
	{name: "small_blocks.flac", args: cat(lavfi("", "sine=f=440:d=2:r=8000"), []string{"-c:a", "flac", "-frame_size", "256"})},
	{name: "voice.opus", args: cat(lavfi("", "sine=f=440:d=2:r=16000"), []string{"-c:a", "libopus", "-application", "voip", "-b:a", "16k"})},
	{name: "stereo.opus", args: cat(lavfi("", "sine=f=440:d=3:r=44100"), []string{"-c:a", "libopus", "-ac", "2", "-metadata", "title=a title"})},
	{name: "51.opus", args: cat(lavfi("", asrc), []string{"-c:a", "libopus", "-ac", "6", "-mapping_family", "1"})},
	{name: "short_frames.ogg", args: cat(lavfi("", asrc), []string{"-c:a", "libopus", "-frame_duration", "2.5", "-application", "lowdelay"})},
	{name: "layer2.mp2", args: cat(lavfi("", asrc), []string{"-c:a", "mp2", "-b:a", "128k", "-ac", "2"})},
	// Transport streams: the packets of 192 bytes of M2TS, NTSC times that
	// are no whole ticks, fields, times that wrap (at 95443.7 s) and streams
	// that are only named.
	{name: "h264_aac.ts", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-metadata:s:a:0", "language=fra"})},
	{name: "h264_aac.m2ts", args: cat(lavfi("testsrc2=d=2:s=1280x720:r=60000/1001", asrc), []string{"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-c:a", "aac", "-ac", "6"})},
	{name: "h264_film.ts", args: cat(lavfi("testsrc2=d=2:s=720x576:r=24000/1001", ""), []string{"-vf", "setsar=16/15", "-c:v", "libx264", "-pix_fmt", "yuv420p"})},
	{name: "h264_interlaced.ts", args: cat(lavfi("testsrc2=d=2:s=720x576:r=25", ""), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-flags", "+ildct+ilme", "-x264opts", "tff=1"})},
	{name: "h264_wrap.ts", args: cat(lavfi(vsrc, asrc), []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-output_ts_offset", "95441"})},
	{name: "aac.ts", args: cat(lavfi("", asrc), []string{"-c:a", "aac", "-ac", "2"})},
	{name: "mp3.ts", args: cat(lavfi("", asrc), []string{"-c:a", "libmp3lame", "-ac", "2"})},
	{name: "prores.mov", args: cat(lavfi(vsrc, ""), []string{"-c:v", "prores_videotoolbox", "-profile:v", "hq"}), opt: true},
}

func TestAgainstFFprobe(t *testing.T) {
	oracle.Require(t)
	dir := t.TempDir()
	for _, fx := range fixtures {
		fx := fx
		t.Run(fx.name, func(t *testing.T) {
			path := filepath.Join(dir, fx.name)
			args := append([]string{}, fx.args...)
			if fx.from != "" {
				args = append([]string{"-i", filepath.Join(dir, fx.from), "-c", "copy"}, args...)
			}
			if err := oracle.TryFFmpeg(append(args, path)...); err != nil {
				// Optional fixtures need a hardware or OS encoder, which
				// only some platforms have. An ffmpeg built without one
				// of the others is an incomplete oracle.
				if fx.opt {
					t.Skipf("fixture not buildable here: %v", err)
				}
				if strings.Contains(err.Error(), "Unknown encoder") {
					oracle.Missing(t, "fixture not buildable here: %v", err)
				}
				t.Fatal(err)
			}
			want := oracle.FFprobe(t, path, "-count_packets")
			var (
				got *videoprobe.Info
				err error
			)
			if fx.decoded {
				d := strconv.FormatFloat(float64(len(oracle.Audio(t, path, "0:a:0")))/48000, 'f', 6, 64)
				t.Logf("ffprobe says %s s; ffmpeg decodes %s s", want.Format.Duration, d)
				want.Format.Duration, want.Streams[0].Duration = d, d
				// The length is that of the samples, not of a frame more
				// or less: the decoder's delay alone is 11 ms at 48 kHz.
				defer func() {
					if s, _ := oracle.Seconds(d); got != nil && math.Abs(got.Duration.Seconds()-s) > 0.001 {
						t.Errorf("duration %.4f s; ffmpeg decodes %.4f s", got.Duration.Seconds(), s)
					}
				}()
			}
			if want.Format.FormatName == "mpegts" {
				// ffprobe counts to where the last packet of sound starts,
				// which holds several frames, and puts times that are about
				// to wrap before zero.
				const wrap = float64(1<<33) / 90000
				fix := func(s *string) {
					if v, ok := oracle.Seconds(*s); ok && v < 0 {
						*s = strconv.FormatFloat(v+wrap, 'f', 6, 64)
					}
				}
				fix(&want.Format.StartTime)
				for i := range want.Streams {
					w := &want.Streams[i]
					fix(&w.StartTime)
					if w.CodecName == "aac" {
						w.Duration = strconv.FormatFloat(float64(len(oracle.Audio(t, path, "0:a:0")))/48000, 'f', 6, 64)
						if len(want.Streams) == 1 {
							want.Format.Duration = w.Duration
						}
					}
				}
			}
			got, err = videoprobe.ProbeFile(context.Background(), path)
			if err != nil {
				t.Fatalf("ProbeFile: %v", err)
			}
			if _, err := got.JSON(); err != nil {
				t.Fatalf("JSON: %v", err)
			}
			compare(t, fx, got, want)
		})
	}
}

func compare(t *testing.T, fx fixture, got *videoprobe.Info, want *oracle.Result) {
	t.Helper()
	if len(got.Streams) != len(want.Streams) {
		t.Fatalf("stream count: got %d, want %d", len(got.Streams), len(want.Streams))
	}
	if got.Fragmented != fx.frag {
		t.Errorf("Fragmented = %v, want %v", got.Fragmented, fx.frag)
	}
	// One frame of the slowest stream is the duration tolerance (SPEC §11).
	tol := 0.045
	if d, ok := oracle.Seconds(want.Format.Duration); ok && !fx.noDur {
		if math.Abs(got.Duration.Seconds()-d) > tol {
			t.Errorf("format duration: got %.4f, want %.4f", got.Duration.Seconds(), d)
		}
	} else if math.Abs(got.Duration.Seconds()-2) > 0.1 {
		t.Errorf("scanned duration: got %.4f, want about 2", got.Duration.Seconds())
	}
	// ffprobe gives a bare MP3 the encoder's and the decoder's delay (1105
	// samples from LAME) as its start time. Here the audio starts at 0: the
	// delay is cut, not played.
	bareMP3 := got.Format == "mp3"
	if st, ok := oracle.Seconds(want.Format.StartTime); ok && math.Abs(got.StartTime.Seconds()-st) > tol && !bareMP3 {
		t.Errorf("format start_time: got %.4f, want %.4f", got.StartTime.Seconds(), st)
	}
	// The tags of a FLAC file are its Vorbis comments, which ffprobe lists.
	if got.Format == "flac" {
		for k, v := range want.Format.Tags {
			if got.Tags[strings.ToLower(k)] != v {
				t.Errorf("tag %s: got %q, want %q", k, got.Tags[strings.ToLower(k)], v)
			}
		}
	}
	for i, w := range want.Streams {
		g := got.Streams[i]
		pre := "stream " + strconv.Itoa(i) + " (" + w.CodecName + "): "
		if g.Kind.String() != w.CodecType {
			t.Errorf(pre+"kind: got %s, want %s", g.Kind, w.CodecType)
		}
		if g.Codec != w.CodecName {
			t.Errorf(pre+"codec: got %q, want %q", g.Codec, w.CodecName)
		}
		if w.Profile != "" && w.Profile != "unknown" && g.Profile != w.Profile && w.CodecName != "mjpeg" && w.CodecName != "flac" && w.CodecName != "mp3" {
			t.Errorf(pre+"profile: got %q, want %q", g.Profile, w.Profile)
		}
		if d, ok := oracle.Seconds(w.Duration); ok && math.Abs(g.Duration.Seconds()-d) > tol {
			t.Errorf(pre+"duration: got %.4f, want %.4f", g.Duration.Seconds(), d)
		}
		if st, ok := oracle.Seconds(w.StartTime); ok && math.Abs(g.StartTime.Seconds()-st) > tol && !bareMP3 {
			t.Errorf(pre+"start_time: got %.4f, want %.4f", g.StartTime.Seconds(), st)
		}
		if n, err := strconv.ParseInt(w.NbReadPackets, 10, 64); err == nil && (w.CodecType == "video" || bareMP3 || got.Format == "flac") && g.Frames != n {
			t.Errorf(pre+"frames: got %d, want %d", g.Frames, n)
		}
		switch w.CodecType {
		case "video":
			v := g.Video
			if v == nil {
				t.Error(pre + "no VideoInfo")
				continue
			}
			if v.Width != w.Width || v.Height != w.Height {
				t.Errorf(pre+"size: got %dx%d, want %dx%d", v.Width, v.Height, w.Width, w.Height)
			}
			if w.Level > 0 && (w.CodecName == "h264" || w.CodecName == "hevc" || w.CodecName == "av1") {
				if j := levelOf(t, got, i); j != w.Level {
					t.Errorf(pre+"level: got %d (%s), want %d", j, g.Level, w.Level)
				}
			}
			if ws := oracle.Ratio(w.SAR); ws > 0 && math.Abs(v.SAR.Float()-ws) > 1e-3 {
				t.Errorf(pre+"SAR: got %v, want %s", v.SAR, w.SAR)
			}
			if wd := oracle.Ratio(w.DAR); wd > 0 && math.Abs(v.DAR.Float()-wd) > 1e-2 {
				t.Errorf(pre+"DAR: got %v, want %s", v.DAR, w.DAR)
			}
			if wr := oracle.Ratio(w.AvgFrameRate); wr > 0 && math.Abs(v.AvgFrameRate.Float()-wr)/wr > 0.02 {
				t.Errorf(pre+"avg_frame_rate: got %v, want %s", v.AvgFrameRate, w.AvgFrameRate)
			}
			if wr := oracle.Ratio(w.RFrameRate); wr > 0 && math.Abs(v.FrameRate.Float()-wr)/wr > 0.001 && !v.Interlaced {
				t.Errorf(pre+"r_frame_rate: got %v, want %s", v.FrameRate, w.RFrameRate)
			}
			if v.VFR {
				t.Error(pre + "flagged VFR, but the fixture is constant rate")
			}
			if wantRot := ((-w.Rotation() % 360) + 360) % 360; v.Rotation != wantRot {
				t.Errorf(pre+"rotation: got %d, want %d (ffprobe %d)", v.Rotation, wantRot, w.Rotation())
			}
			if bits, chroma := pixFmt(w.PixFmt); bits > 0 {
				if v.BitDepth != bits {
					t.Errorf(pre+"bit depth: got %d, want %d (%s)", v.BitDepth, bits, w.PixFmt)
				}
				if v.Chroma != chroma && v.Chroma != "" {
					t.Errorf(pre+"chroma: got %s, want %s (%s)", v.Chroma, chroma, w.PixFmt)
				}
			}
			wantInterlaced := w.FieldOrder != "" && w.FieldOrder != "progressive" && w.FieldOrder != "unknown"
			if v.Interlaced != wantInterlaced {
				t.Errorf(pre+"interlaced: got %v, want field_order %q", v.Interlaced, w.FieldOrder)
			}
			for _, c := range []struct{ name, got, want string }{
				{"color_range", v.ColorRange, w.ColorRange},
				{"color_space", v.ColorMatrix, w.ColorSpace},
				{"color_transfer", v.ColorTransfer, w.ColorTransfer},
				{"color_primaries", v.ColorPrimaries, w.ColorPrim},
			} {
				// ffprobe leaves unknown values out; the JPEG colour model is a decoder convention.
				if c.want != "" && c.want != "unknown" && c.got != c.want && w.CodecName != "mjpeg" && w.CodecName != "prores" {
					t.Errorf(pre+"%s: got %q, want %q", c.name, c.got, c.want)
				}
			}
			if v.HDR != fx.hdr {
				t.Errorf(pre+"HDR: got %q, want %q", v.HDR, fx.hdr)
			}
		case "audio":
			a := g.Audio
			if a == nil {
				t.Error(pre + "no AudioInfo")
				continue
			}
			if strconv.Itoa(a.SampleRate) != w.SampleRate {
				t.Errorf(pre+"sample rate: got %d, want %s", a.SampleRate, w.SampleRate)
			}
			if a.Channels != w.Channels {
				t.Errorf(pre+"channels: got %d, want %d", a.Channels, w.Channels)
			}
			if w.ChannelLayout != "" && w.ChannelLayout != "unknown" && a.ChannelLayout != w.ChannelLayout {
				t.Errorf(pre+"layout: got %q, want %q", a.ChannelLayout, w.ChannelLayout)
			}
			if strings.HasPrefix(w.CodecName, "pcm") && w.BitsPerSample > 0 && a.BitDepth != w.BitsPerSample {
				t.Errorf(pre+"bit depth: got %d, want %d", a.BitDepth, w.BitsPerSample)
			}
			// A FLAC stream's sample size is ffprobe's bits_per_raw_sample.
			if n, err := strconv.Atoi(w.BitsPerRaw); err == nil && w.CodecName == "flac" && a.BitDepth != n {
				t.Errorf(pre+"bit depth: got %d, want %d", a.BitDepth, n)
			}
		}
	}
}

func levelOf(t *testing.T, info *videoprobe.Info, i int) int {
	s := info.Streams[i]
	parts := strings.SplitN(s.Level, ".", 2)
	if len(parts) != 2 {
		return -1
	}
	major, _ := strconv.Atoi(parts[0])
	minor, _ := strconv.Atoi(parts[1])
	switch s.Codec {
	case "h264":
		return major*10 + minor
	case "hevc":
		return major*30 + minor*3
	case "av1":
		return (major-2)<<2 | minor
	}
	return -1
}

func pixFmt(p string) (bits int, chroma string) {
	if p == "" {
		return 0, ""
	}
	bits = 8
	for _, b := range []int{10, 12} {
		if strings.Contains(p, "p"+strconv.Itoa(b)) || strings.Contains(p, "p0"+strconv.Itoa(b)) {
			bits = b
		}
	}
	switch {
	case strings.Contains(p, "420"), strings.HasPrefix(p, "nv12"), strings.HasPrefix(p, "p010"):
		chroma = "4:2:0"
	case strings.Contains(p, "422"), strings.HasPrefix(p, "p210"):
		chroma = "4:2:2"
	case strings.Contains(p, "444"):
		chroma = "4:4:4"
	default:
		return 0, ""
	}
	return bits, chroma
}

func TestFastStart(t *testing.T) {
	oracle.Require(t)
	dir := t.TempDir()
	for _, c := range []struct {
		name  string
		flags string
		want  bool
	}{{"fast.mp4", "+faststart", true}, {"slow.mp4", "0", false}} {
		path := filepath.Join(dir, c.name)
		oracle.FFmpeg(t, "-f", "lavfi", "-i", vsrc, "-c:v", "libx264", "-movflags", c.flags, path)
		info, err := videoprobe.ProbeFile(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if info.FastStart != c.want {
			t.Errorf("%s: FastStart = %v, want %v", c.name, info.FastStart, c.want)
		}
	}
}

// TestRotation checks the tkhd display matrix for all four orientations.
func TestRotation(t *testing.T) {
	oracle.Require(t)
	dir := t.TempDir()
	base := filepath.Join(dir, "base.mp4")
	oracle.FFmpeg(t, "-f", "lavfi", "-i", vsrc, "-c:v", "libx264", "-pix_fmt", "yuv420p", base)
	for _, deg := range []int{0, 90, 180, 270} {
		path := filepath.Join(dir, "rot"+strconv.Itoa(deg)+".mp4")
		oracle.FFmpeg(t, "-display_rotation", strconv.Itoa(deg), "-i", base, "-c", "copy", path)
		want := ((-oracle.FFprobe(t, path).Streams[0].Rotation() % 360) + 360) % 360
		info, err := videoprobe.ProbeFile(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		got := info.Streams[0].Video.Rotation
		if got != want {
			t.Errorf("display_rotation %d: got %d, want %d", deg, got, want)
		}
		if deg != 0 && got == 0 {
			t.Errorf("display_rotation %d: fixture carries no rotation", deg)
		}
	}
}

// TestVFR checks that dropped frames with preserved timestamps are flagged.
func TestVFR(t *testing.T) {
	oracle.Require(t)
	dir := t.TempDir()
	for _, name := range []string{"vfr.mp4", "vfr.mkv"} {
		path := filepath.Join(dir, name)
		oracle.FFmpeg(t, "-f", "lavfi", "-i", "testsrc2=d=4:s=320x240:r=30",
			"-vf", "select='not(eq(mod(n,7),3))*not(eq(mod(n,5),1))'", "-fps_mode", "vfr", "-c:v", "libx264", "-pix_fmt", "yuv420p", path)
		info, err := videoprobe.ProbeFile(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		v := info.Streams[0].Video
		if !v.VFR {
			t.Errorf("%s: VFR not flagged (rate %v, avg %v)", name, v.FrameRate, v.AvgFrameRate)
		}
		want := oracle.Ratio(oracle.FFprobe(t, path).Streams[0].AvgFrameRate)
		// For Matroska ffprobe echoes the nominal rate; only MP4 carries a measured average.
		if name == "vfr.mp4" && math.Abs(v.AvgFrameRate.Float()-want)/want > 0.03 {
			t.Errorf("%s: avg frame rate %v, want %.3f", name, v.AvgFrameRate, want)
		}
	}
}
