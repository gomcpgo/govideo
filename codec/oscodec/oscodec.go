// Package oscodec reaches the codecs of the operating system: VideoToolbox
// and AudioToolbox on macOS, Media Foundation on Windows (SPEC §6). It is
// how govideo handles the patent-pooled formats (H.264, HEVC, AAC) that it
// never implements itself. On platforms without a backend every constructor
// returns ErrUnsupported.
//
// The bindings use purego on macOS and syscall on Windows; there is no cgo.
//
// The two systems do not have the same codecs. On Windows the H.264 encoder
// is the one that runs in software; HEVC is there only when the HEVC Video
// Extensions are installed; AAC is decoded in up to six channels; and the AAC
// encoder's sample rates depend on the version of Windows. What a system
// lacks is an error that is ErrUnsupported.
//
// Video is decoded on the graphics processor where there is one for the
// stream: VideoToolbox chooses by itself, and on Windows the decoders use
// the adapter the system lists first, and the processor for what that cannot
// decode. Two environment variables are read on Windows, for finding out
// whether a fault is a graphics driver's: GOVIDEO_MF_GPU=0 keeps every
// decoder of the process in software, and GOVIDEO_MF_ADAPTER=n uses the
// adapter numbered n, from 0, in place of the first.
//
// Still pictures whose codec is one of these (HEIC is HEVC) are decoded by
// the system's picture decoder, DecodeImage: ImageIO on macOS, the Windows
// Imaging Component on Windows.
package oscodec

import (
	"errors"
	"fmt"
	"sync/atomic"
)

// ErrUnsupported reports that this platform has no operating-system codec
// backend, or that the backend lacks the requested codec.
var ErrUnsupported = errors.New("oscodec: no operating-system codec for this format on this platform")

// ErrNoQualityMode reports that the H.264 encoder of this machine has no
// quality-targeted rate control (the software encoder used where there is
// no hardware one, for example). Ask for a bit rate instead.
var ErrNoQualityMode = errors.New("oscodec: the H.264 encoder has no quality-targeted mode")

// VideoConfig describes a compressed video stream to decode.
type VideoConfig struct {
	Codec         string // "h264" or "hevc"
	Width, Height int    // coded picture size from the container
	// Record is the decoder configuration record from the container: avcC
	// for H.264, hvcC for HEVC.
	Record []byte
	// Matrix is the H.273 matrix coefficients code signalled by the stream
	// or container (1 = BT.709, 5 or 6 = BT.601, 9 = BT.2020). 0 leaves it
	// to the decoder, which may not know either.
	Matrix int
	// Deep asks for pictures with all the bits of a stream of more than 8:
	// each is then a codec.DeepPicture, and DeepFrame gives its 10-bit
	// samples. Frame still gives 8. It is for high dynamic range streams,
	// whose tone mapping needs the bits; without it the system reduces every
	// picture to 8 bits itself.
	Deep bool
	// Software asks for a decoder that runs on the processor alone. Without
	// it a decoder of Windows uses the graphics processor for the streams that
	// can decode, and the processor for the rest. On macOS the system chooses
	// and this is not looked at.
	Software bool
}

// Restarter is a video decoder that can go on to decode another stream
// without being closed and opened again, which spares setting up a decoder
// session for every clip of a timeline. The decoders NewVideoDecoder returns
// implement it where the platform has a backend.
type Restarter interface {
	// Restart makes the decoder ready for the stream c describes, as a newly
	// opened decoder would be, and reports whether it could. The pictures of
	// the stream before are released. On false the decoder is as it was.
	Restart(c VideoConfig) bool
}

// DecoderStats counts what the video decoders of this process have done. It
// is for tests and diagnostics.
type DecoderStats struct {
	Sessions int64 // decoder sessions opened
	Reused   int64 // streams decoded on the session of an earlier stream
	Pictures int64 // decoded pictures handed out and not yet released
	// Failures counts samples the system decoder could not decode, whether
	// or not the caller went on: a stream trimmed between keyframes may
	// fail on pictures before the cut and still export.
	Failures int64
	// Graphics counts the pictures decoded on the graphics processor, where
	// the backend can tell: on Windows. It is how a test knows which decoder
	// it has run.
	Graphics int64
}

var stats struct{ sessions, reused, pictures, failures, graphics atomic.Int64 }

// VideoDecoderStats returns the counts so far.
func VideoDecoderStats() DecoderStats {
	return DecoderStats{Sessions: stats.sessions.Load(), Reused: stats.reused.Load(), Pictures: stats.pictures.Load(),
		Failures: stats.failures.Load(), Graphics: stats.graphics.Load()}
}

// EncodeConfig describes an H.264 encode.
//
// Rate control is chosen by Quality and Bitrate. Quality alone asks for a
// constant picture quality and lets the size follow the content. Bitrate
// alone asks for a long-term average rate. MaxBitrate may be added to a
// Bitrate as a ceiling; neither system keeps to one in quality mode
// (VideoToolbox drops the quality for a bit rate, Media Foundation ignores
// the ceiling).
type EncodeConfig struct {
	Width, Height      int
	FrameNum, FrameDen int64 // frame rate
	// Quality, above 0 and up to 1, is the quality the encoder holds; 0
	// leaves rate control to Bitrate.
	Quality float64
	Bitrate int // average bits per second; 0 = no target
	// MaxBitrate is a hard limit on the bits in any one second; 0 = none.
	MaxBitrate  int
	KeyInterval int // maximum frames between keyframes
	// Reorder lets the encoder use B-frames. Samples then come out in decode
	// order, which differs from presentation order: EncodedFrame.Index tells
	// them apart, and the container needs composition offsets.
	Reorder bool
}

// AudioConfig describes a compressed audio stream to decode.
type AudioConfig struct {
	Codec      string // "aac"
	SampleRate int    // output rate (the extension rate for HE-AAC)
	Channels   int
	// Config is the AudioSpecificConfig.
	Config []byte
}

// AudioEncodeConfig describes an AAC-LC encode.
type AudioEncodeConfig struct {
	SampleRate, Channels int
	// Bitrate is in bits per second. A system encoder has a list of rates
	// for each sample rate and channel count, and the one nearest to Bitrate
	// is used; 0 leaves the choice to the encoder. The encoder's Bitrate
	// method says what it came to.
	Bitrate int
}

// unsupportedError is an ErrUnsupported that says what the system lacks.
type unsupportedError struct{ what string }

func (e *unsupportedError) Error() string        { return "oscodec: " + e.what }
func (e *unsupportedError) Is(target error) bool { return target == ErrUnsupported }

// MaxImageBytes is the largest picture file DecodeImage takes, and
// MaxImageSide and MaxImagePixels the largest picture it gives: a file is
// not trusted, and a picture is four bytes a pixel in memory.
const (
	MaxImageBytes  = 1 << 30
	MaxImageSide   = 1 << 15
	MaxImagePixels = 1 << 27
)

// checkImageSize refuses a picture too large to decode, or with no size.
func checkImageSize(w, h int64) error {
	if w <= 0 || h <= 0 || w > MaxImageSide || h > MaxImageSide || w*h > MaxImagePixels {
		return fmt.Errorf("oscodec: a picture of %dx%d is outside what is decoded", w, h)
	}
	return nil
}
