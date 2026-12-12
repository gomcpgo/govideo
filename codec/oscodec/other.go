//go:build !darwin && !(windows && (amd64 || arm64))

package oscodec

import (
	"image"

	"github.com/gomcpgo/govideo/codec"
)

// Load reports whether the operating-system codec frameworks are usable.
func Load() error { return ErrUnsupported }

// NewVideoDecoder returns a decoder for an H.264 or HEVC stream.
func NewVideoDecoder(VideoConfig) (codec.VideoStreamDecoder, error) { return nil, ErrUnsupported }

// NewH264Encoder returns an H.264 High profile encoder.
func NewH264Encoder(EncodeConfig) (codec.VideoStreamEncoder, error) { return nil, ErrUnsupported }

// NewAudioDecoder returns a decoder for an AAC stream.
func NewAudioDecoder(AudioConfig) (codec.AudioDecoder, error) { return nil, ErrUnsupported }

// NewAACEncoder returns an AAC-LC encoder.
func NewAACEncoder(AudioEncodeConfig) (codec.AudioStreamEncoder, error) { return nil, ErrUnsupported }

// PairsFields reports what the H.264 decoder does with a frame whose two
// fields come in two samples; there is no decoder here.
const PairsFields = false

// Has reports whether the system has a decoder for the codec named; there is
// none here.
func Has(string) bool { return false }

// DecodeImage decodes a still picture in a format the operating system
// reads and govideo does not (HEIC); there is no decoder here.
func DecodeImage([]byte) (image.Image, int, error) { return nil, 0, ErrUnsupported }
