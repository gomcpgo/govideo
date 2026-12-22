// Package videoprobe reports timing, codec and resolution information about
// media files: a pure-Go subset of ffprobe.
//
// It reads container structure and codec configuration headers only. It never
// decodes audio or video, has no third-party dependencies, and behaves the
// same on every platform. Input is treated as untrusted: parsing is
// bounds-checked and allocation is capped.
package videoprobe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gomcpgo/govideo/internal/container/avi"
	"github.com/gomcpgo/govideo/internal/container/flac"
	"github.com/gomcpgo/govideo/internal/container/isobmff"
	"github.com/gomcpgo/govideo/internal/container/matroska"
	"github.com/gomcpgo/govideo/internal/container/mp3"
	"github.com/gomcpgo/govideo/internal/container/ogg"
	"github.com/gomcpgo/govideo/internal/container/wav"
)

// ErrUnknownFormat reports a file whose container format is not recognised.
var ErrUnknownFormat = errors.New("videoprobe: unrecognised container format")

// UnsupportedFormatError reports a file whose format was recognised but is
// not one this package reads. errors.Is(err, ErrUnknownFormat) is true for
// it, so callers that only ask "can this be probed" need no change.
type UnsupportedFormatError struct {
	// Format is a short name: "ogg", "ac3", "adts", "mpegts", "mxf", "heif",
	// "asf" or "flv".
	Format string
}

var unsupportedNames = map[string]string{
	"ogg": "Ogg", "ac3": "raw AC-3", "adts": "raw AAC (ADTS)",
	"mpegts": "MPEG transport stream", "mxf": "MXF", "heif": "HEIF/HEIC/AVIF image", "asf": "ASF/WMV", "flv": "FLV",
}

func (e *UnsupportedFormatError) Error() string {
	return "videoprobe: " + unsupportedNames[e.Format] + " files are not supported"
}

// Is makes the error match ErrUnknownFormat.
func (e *UnsupportedFormatError) Is(target error) bool { return target == ErrUnknownFormat }

// sniffUnsupported names well-known formats that are not read, from the
// first bytes of the file (and, for transport streams, the sync bytes of
// the following packets).
func sniffUnsupported(head []byte, r io.ReaderAt) string {
	has := func(off int, s string) bool { return len(head) >= off+len(s) && string(head[off:off+len(s)]) == s }
	at := func(off int64) byte {
		var b [1]byte
		if _, err := r.ReadAt(b[:], off); err != nil {
			return 0
		}
		return b[0]
	}
	switch {
	case has(4, "ftyp") && len(head) >= 12:
		switch string(head[8:12]) {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "avif", "avis":
			return "heif"
		}
	case has(0, "OggS"):
		return "ogg"
	case has(0, "FLV\x01"):
		return "flv"
	case has(0, "\x30\x26\xb2\x75\x8e\x66\xcf\x11"):
		return "asf"
	case has(0, "\x06\x0e\x2b\x34\x02\x05\x01\x01"):
		return "mxf"
	case len(head) >= 2 && head[0] == 0x0b && head[1] == 0x77:
		return "ac3"
	case len(head) >= 1 && head[0] == 0x47 && at(188) == 0x47 && at(376) == 0x47:
		return "mpegts"
	case len(head) >= 5 && head[4] == 0x47 && at(196) == 0x47 && at(388) == 0x47:
		return "mpegts" // 192-byte packets (M2TS, AVCHD)
	case len(head) >= 2 && head[0] == 0xff && head[1]&0xf6 == 0xf0:
		return "adts"
	}
	return ""
}

// Rational is a rational number (frame rates, aspect ratios, time bases).
type Rational struct{ Num, Den int64 }

// Float returns the value as a float64 (0 if Den is 0).
func (r Rational) Float() float64 {
	if r.Den == 0 {
		return 0
	}
	return float64(r.Num) / float64(r.Den)
}

func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// Kind is the kind of a stream.
type Kind int

const (
	Video Kind = iota
	Audio
	Subtitle
	Data
)

func (k Kind) String() string {
	if k < Video || k > Data {
		return "data"
	}
	return [...]string{"video", "audio", "subtitle", "data"}[k]
}

// Info describes a media file.
type Info struct {
	Format     string // "mp4", "mov", "matroska", "webm", "wav", "avi", "mp3", "flac"
	Duration   time.Duration
	StartTime  time.Duration
	BitRate    int64 // bits per second, overall
	Size       int64
	FastStart  bool // MP4/MOV: moov precedes mdat
	Fragmented bool // MP4: movie fragments present
	Tags       map[string]string
	Streams    []Stream
}

// Stream describes one track.
type Stream struct {
	Index     int
	ID        int64  // container track ID (MP4), track number (Matroska) or stream number (AVI)
	Kind      Kind   // Video, Audio, Subtitle, Data
	Codec     string // "h264", "hevc", "av1", "vp9", "aac", "opus", ...; "" if unknown
	CodecTag  string // "avc1", "hvc1", "mp4a", "V_VP9", ...
	Profile   string
	Level     string // e.g. "4.1"
	TimeBase  Rational
	StartTime time.Duration
	Duration  time.Duration
	BitRate   int64
	Frames    int64 // 0 if unknown
	Language  string
	Default   bool
	Video     *VideoInfo
	Audio     *AudioInfo

	level int // codec-native level number, as ffprobe prints it
}

// VideoInfo holds the video-specific fields of a stream.
type VideoInfo struct {
	Width, Height           int // display size after cropping
	CodedWidth, CodedHeight int
	SAR, DAR                Rational
	FrameRate, AvgFrameRate Rational
	VFR                     bool
	Rotation                int // degrees clockwise to apply for display: 0, 90, 180, 270
	// Mirrored reports a display matrix that reflects the picture: after
	// rotating, flip it left to right.
	Mirrored       bool
	BitDepth       int
	Chroma         string // "4:2:0", "4:2:2", "4:4:4"
	Interlaced     bool
	ColorPrimaries string
	ColorTransfer  string
	ColorMatrix    string
	ColorRange     string // "tv", "pc" or ""
	HDR            string // "", "hlg", "pq"
	DolbyVision    *DolbyVisionInfo
}

// DolbyVisionInfo is the Dolby Vision configuration of a video stream.
type DolbyVisionInfo struct {
	Profile       int
	Level         int
	Compatibility int // bl_signal_compatibility_id: 1 = HDR10, 2 = SDR, 4 = HLG
	RPU, EL, BL   bool
	VersionMajor  int
	VersionMinor  int
}

// AudioInfo holds the audio-specific fields of a stream.
type AudioInfo struct {
	SampleRate, Channels, BitDepth int
	ChannelLayout                  string
}

// ProbeFile inspects the media file at path.
func ProbeFile(ctx context.Context, path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return Probe(ctx, f, st.Size())
}

// Probe inspects a media file of the given size read through r.
func Probe(ctx context.Context, r io.ReaderAt, size int64) (*Info, error) {
	head := make([]byte, 64)
	n, err := r.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return nil, err
	}
	head = head[:n]
	var info *Info
	if f := sniffUnsupported(head, r); f == "heif" {
		return nil, &UnsupportedFormatError{Format: f} // would otherwise be taken for an MP4
	}
	switch {
	case matroska.Sniff(head):
		f, err := matroska.Open(ctx, r, size)
		if err != nil {
			return nil, err
		}
		info = fromMatroska(f)
	case wav.Sniff(head):
		f, err := wav.Open(ctx, r, size)
		if err != nil {
			return nil, err
		}
		info = fromWAV(f)
	case avi.Sniff(head):
		f, err := avi.Open(ctx, r, size)
		if err != nil {
			return nil, err
		}
		info = fromAVI(f)
	case isobmff.Sniff(head):
		f, err := isobmff.Open(ctx, r, size)
		if err != nil {
			return nil, err
		}
		info = fromISOBMFF(f)
	case ogg.Sniff(head):
		f, err := ogg.Open(ctx, r, size)
		var other *ogg.UnsupportedError
		if errors.As(err, &other) || errors.Is(err, ogg.ErrNotOgg) {
			return nil, &UnsupportedFormatError{Format: "ogg"} // Ogg with no Opus stream in it
		}
		if err != nil {
			return nil, err
		}
		info = fromOgg(f)
	case isFLAC(head, r, size):
		f, err := flac.Open(ctx, r, size)
		if errors.Is(err, flac.ErrNotFLAC) {
			return nil, ErrUnknownFormat // the marker and nothing behind it
		}
		if err != nil {
			return nil, err
		}
		info = fromFLAC(f)
	case mp3.Sniff(head):
		// Last: an ID3 tag or twelve set bits say little, and Open looks
		// for the frames themselves.
		f, err := mp3.Open(ctx, r, size)
		if errors.Is(err, mp3.ErrNotMP3) {
			return nil, notMP3(r, size)
		}
		if err != nil {
			return nil, err
		}
		info = fromMP3(f)
	default:
		if f := sniffUnsupported(head, r); f != "" {
			return nil, &UnsupportedFormatError{Format: f}
		}
		return nil, ErrUnknownFormat
	}
	info.Size = size
	if info.Duration > 0 {
		info.BitRate = int64(float64(size) * 8 / info.Duration.Seconds())
	}
	for i := range info.Streams {
		info.Streams[i].Index = i
	}
	return info, nil
}

// isFLAC reports whether a file has the marker of a FLAC file where it
// starts, or behind the ID3v2 tags that some programs put in front of one.
func isFLAC(head []byte, r io.ReaderAt, size int64) bool {
	if flac.Sniff(head) {
		return true
	}
	if len(head) < 3 || string(head[:3]) != "ID3" {
		return false
	}
	var marker [4]byte
	off := mp3.SkipTags(r, size)
	if off+4 > size {
		return false
	}
	_, err := r.ReadAt(marker[:], off)
	return err == nil && flac.Sniff(marker[:])
}

// notMP3 is the error for a file that starts like an MPEG audio file and
// holds no frames. ID3 tags are also put in front of other audio (raw AAC),
// so what follows them is looked at.
func notMP3(r io.ReaderAt, size int64) error {
	if off := mp3.SkipTags(r, size); off > 0 && off < size {
		rest := io.NewSectionReader(r, off, size-off)
		head := make([]byte, 64)
		n, _ := rest.ReadAt(head, 0)
		if f := sniffUnsupported(head[:n], rest); f != "" {
			return &UnsupportedFormatError{Format: f}
		}
	}
	return ErrUnknownFormat
}

// --- helpers ----------------------------------------------------------------

func gcd(a, b int64) int64 {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func reduce(n, d int64) Rational {
	if d == 0 {
		return Rational{}
	}
	if g := gcd(n, d); g > 1 {
		n, d = n/g, d/g
	}
	return Rational{n, d}
}

// ticks converts n ticks of 1/scale seconds to a Duration without overflow.
func ticks(n int64, scale int64) time.Duration {
	if scale <= 0 {
		return 0
	}
	sec := n / scale
	rem := n % scale
	const maxSec = int64(1) << 33
	if sec > maxSec || sec < -maxSec {
		return 0
	}
	return time.Duration(sec)*time.Second + time.Duration(float64(rem)/float64(scale)*1e9+0.5*sign(rem))
}

func sign(v int64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

// approxRate turns a measured frame rate into a tidy rational, preferring
// the standard integer and NTSC (x/1001) rates.
func approxRate(fps float64) Rational {
	if !(fps > 0) || fps > 1e6 {
		return Rational{}
	}
	if r := float64(int64(fps + 0.5)); r > 0 && abs(fps-r)/r < 0.0005 {
		return Rational{int64(r), 1}
	}
	if r := float64(int64(fps*1.001 + 0.5)); r > 0 && abs(fps*1.001-r)/r < 0.0005 {
		return Rational{int64(r) * 1000, 1001}
	}
	return reduce(int64(fps*1000+0.5), 1000)
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func hdrKind(transfer int) string {
	switch transfer {
	case 16:
		return "pq"
	case 18:
		return "hlg"
	}
	return ""
}

// maskLayout names the layout of ch channels whose speakers a WAVE channel
// mask lists (0 for none). Seven channels come in two orders: 6.1 with the
// back centre ahead of the side pair, and "6.1(back)" with it after a back
// pair. Four are a pair in front with a pair behind (quad), with a centre in
// front and one behind (4.0), or with a centre and the LFE (3.1).
func maskLayout(mask uint32, ch int) string {
	switch {
	case ch == 7 && mask == 0x13f: // FL FR FC LFE BL BR BC
		return "6.1(back)"
	case ch == 7 && mask == 0x70f: // FL FR FC LFE BC SL SR
		return "6.1"
	case ch == 4 && mask == 0x33: // FL FR BL BR
		return "quad"
	case ch == 4 && mask == 0x107: // FL FR FC BC
		return "4.0"
	case ch == 4 && mask == 0xf: // FL FR FC LFE
		return "3.1"
	}
	return defaultLayout(ch)
}

func defaultLayout(ch int) string {
	switch ch {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	}
	return ""
}

func (v *VideoInfo) setAspect(sarN, sarD int64) {
	if sarN <= 0 || sarD <= 0 {
		sarN, sarD = 1, 1
	}
	v.SAR = reduce(sarN, sarD)
	if v.Width > 0 && v.Height > 0 {
		v.DAR = reduce(int64(v.Width)*v.SAR.Num, int64(v.Height)*v.SAR.Den)
	}
}

func levelString(codec string, level int) string {
	if level <= 0 && codec != "av1" || level < 0 {
		return ""
	}
	switch codec {
	case "h264":
		if level == 9 {
			return "1b"
		}
		return fmt.Sprintf("%d.%d", level/10, level%10)
	case "hevc":
		return fmt.Sprintf("%d.%d", level/30, level%30/3)
	case "av1":
		return fmt.Sprintf("%d.%d", 2+level>>2, level&3)
	case "vp9":
		return fmt.Sprintf("%d.%d", level/10, level%10)
	}
	return fmt.Sprint(level)
}
