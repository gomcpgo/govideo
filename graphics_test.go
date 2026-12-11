package govideo_test

import (
	"bytes"
	"context"
	"image"
	"path/filepath"
	"testing"
	"time"

	"github.com/gomcpgo/govideo"
	"github.com/gomcpgo/govideo/codec/oscodec"
	"github.com/gomcpgo/govideo/internal/oracle"
)

// TestGraphicsDecodingOfFiles decodes files twice, on the graphics processor
// and in software, and wants the same of both: the same pictures, sample for
// sample, or a failure from both. The files are of the kinds whose pictures
// lie differently in a decoder's buffers (frames, fields, 8 bits and 10,
// cropped sizes), one that a graphics processor refuses and the software
// decoder takes (H.264 of 7680x4320), and one that neither decodes (HEVC in
// 4:2:2), which a decoder on the graphics processor once waited on without
// end after its first failure.
//
// Only Windows has the two decoders to choose between (see
// oscodec.VideoConfig.Software), and only a machine whose graphics adapter
// decodes video runs the first: elsewhere there is nothing to compare, and
// the test skips.
func TestGraphicsDecodingOfFiles(t *testing.T) {
	oracle.Require(t)
	requireOS(t)
	dir := t.TempDir()
	x265 := func(pix string) []string {
		return []string{"-c:v", "libx265", "-preset", "veryfast", "-pix_fmt", pix, "-tag:v", "hvc1", "-x265-params", "log-level=error:bframes=3"}
	}
	x264 := []string{"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-bf", "3"}
	fixtures := []struct {
		name, size string
		frames     string
		args       []string
		hevc       bool
	}{
		{"h264_720p.mp4", "1280x720", "45", x264, false},
		{"h264_cropped.mp4", "642x362", "45", x264, false},
		{"h264_fields.mp4", "1280x720", "45", append([]string{"-flags", "+ildct+ilme", "-x264opts", "tff=1"}, x264...), false},
		{"h264_4320p.mp4", "7680x4320", "4", []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p"}, false},
		{"hevc_main.mp4", "1280x720", "45", x265("yuv420p"), true},
		{"hevc_main10.mp4", "1282x722", "45", x265("yuv420p10le"), true},
		{"hevc_422.mp4", "1280x720", "45", x265("yuv422p10le"), true},
	}
	// frame returns the picture of a file at a time from one of the two
	// decoders, reduced so that the largest of them is a small picture too.
	frame := func(path string, at time.Duration, software bool) (image.Image, error) {
		if software {
			defer govideo.HookSoftwareDecoding()()
		}
		return govideo.Frame(context.Background(), path, govideo.FrameOptions{At: at, Width: 960})
	}
	for i, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			if fx.hevc {
				requireHEVC(t)
			}
			path := filepath.Join(dir, fx.name)
			args := append([]string{"-f", "lavfi", "-i", "testsrc2=size=" + fx.size + ":rate=30", "-frames:v", fx.frames}, fx.args...)
			if err := oracle.TryFFmpeg(append(args, path)...); err != nil {
				oracle.Missing(t, "the oracle cannot make this fixture: %v", err)
			}
			before := oscodec.VideoDecoderStats().Graphics
			// The second time is past the first sync sample, so every
			// picture before it is decoded and dropped unread; a decoder
			// that has failed on the first is asked again.
			for _, at := range []time.Duration{0, time.Second, 100 * time.Millisecond} {
				got, gotErr := frame(path, at, false)
				want, wantErr := frame(path, at, true)
				if (gotErr == nil) != (wantErr == nil) {
					t.Fatalf("at %v: on the graphics processor: %v; in software: %v", at, gotErr, wantErr)
				}
				if gotErr != nil {
					continue
				}
				g, w := got.(*image.RGBA), want.(*image.RGBA)
				if g.Rect != w.Rect || !bytes.Equal(g.Pix, w.Pix) {
					t.Errorf("at %v: the picture decoded on the graphics processor (%v) is not the one decoded in software (%v)",
						at, g.Rect, w.Rect)
				}
			}
			if i == 0 && oscodec.VideoDecoderStats().Graphics == before {
				t.Skip("no decoder ran on the graphics processor (the platform has one decoder, no adapter of this machine decodes video, or GOVIDEO_MF_GPU=0): nothing to compare")
			}
		})
		if i == 0 && t.Failed() {
			return
		}
	}
}
