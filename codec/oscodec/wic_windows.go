//go:build windows && (amd64 || arm64)

package oscodec

// The Windows Imaging Component, which decodes the still picture formats
// that are a patent-pooled codec inside (HEIC is HEVC). It is reached as
// Media Foundation is, through COM by method number; the numbers, the
// identifiers and the error codes are those of the Windows SDK headers
// (wincodec.h, objidl.h, winerror.h, mferror.h).
//
// Windows has the decoder of the HEIF container only where the HEIF Image
// Extensions are installed, and that decoder finds the codec of the picture
// among the Media Foundation transforms: HEVC where the HEVC Video
// Extensions are installed, AV1 (for AVIF) where the AV1 Video Extension is.

import (
	"fmt"
	"image"
	"sync"
	"unsafe"
)

var (
	// CLSID_WICImagingFactory1, which every version of Windows since 7 has.
	clsidImagingFactory = guid{0xcacaf262, 0x9370, 0x4615, [8]byte{0xa1, 0x3b, 0x9f, 0x55, 0x39, 0xda, 0x4c, 0x0a}}
	iidImagingFactory   = guid{0xec5ec8a9, 0xc395, 0x4314, [8]byte{0x9c, 0x77, 0x54, 0xd7, 0xa9, 0x35, 0xff, 0x70}}
	// GUID_WICPixelFormat32bppRGBA: red first, alpha not multiplied in.
	pixelFormatRGBA = guid{0xf5c7ad2d, 0x6a8d, 0x43dd, [8]byte{0xa7, 0xa8, 0xa2, 0x99, 0x35, 0x26, 0x1a, 0xe9}}
)

const (
	// IStream.
	slotStreamWrite = 4
	slotStreamSeek  = 5

	// IWICImagingFactory.
	slotCreateDecoderFromStream = 4

	// IWICBitmapDecoder.
	slotGetFrame = 13

	// IWICBitmapSource, which a frame of a decoder begins with.
	slotGetSize    = 3
	slotCopyPixels = 7

	hrUnknownImageFormat = 0x88982F07 // WINCODEC_ERR_UNKNOWNIMAGEFORMAT
	hrComponentNotFound  = 0x88982F50 // WINCODEC_ERR_COMPONENTNOTFOUND
	hrComponentInit      = 0x88982F8B // WINCODEC_ERR_COMPONENTINITIALIZEFAILURE
	hrCodecNotFound      = 0xC00D5212 // MF_E_TOPO_CODEC_NOT_FOUND
	hrClassNotRegistered = 0x80040154 // REGDB_E_CLASSNOTREG
)

var (
	wicOnce sync.Once
	wicErr  error

	createStreamOnHGlobal, wicConvertBitmapSource proc
)

// loadWIC finds the functions the still decoder needs, once.
func loadWIC() error {
	if err := Load(); err != nil {
		return err
	}
	wicOnce.Do(func() {
		for _, l := range []struct {
			dll  string
			name string
			into *proc
		}{
			{"ole32.dll", "CreateStreamOnHGlobal", &createStreamOnHGlobal},
			{"windowscodecs.dll", "WICConvertBitmapSource", &wicConvertBitmapSource},
		} {
			if err := systemProcs(l.dll, []string{l.name}, []*proc{l.into}); err != nil {
				wicErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
				return
			}
		}
	})
	return wicErr
}

// noImageDecoder reports whether a failing HRESULT of the imaging component
// says that the system lacks a decoder: of the container, or of the codec
// inside it.
func noImageDecoder(hr uint32) bool {
	switch hr {
	case hrUnknownImageFormat, hrComponentNotFound, hrComponentInit, hrCodecNotFound, hrClassNotRegistered:
		return true
	}
	return false
}

// imageErr is the error of a call of the imaging component that failed.
func imageErr(what string, hr uint32) error {
	if noImageDecoder(hr) {
		return &unsupportedError{fmt.Sprintf("the system has no decoder for this picture (%s: HRESULT 0x%08X)", what, hr)}
	}
	return mfErr(what, hr)
}

// DecodeImage decodes a still picture in a format the operating system
// reads and govideo does not: HEIC, and AVIF where the system has a decoder
// for it. The picture is the first one of the file, in 8 bits, with its
// transparency if it has any.
//
// The second result is the EXIF orientation still to be applied to the
// picture, 1 for none: Windows turns a picture as its file asks while
// decoding it, so it is always 1 here.
//
// A system without a decoder for the picture gives an error that is
// ErrUnsupported.
func DecodeImage(data []byte) (image.Image, int, error) {
	if err := loadWIC(); err != nil {
		return nil, 0, err
	}
	if len(data) == 0 || len(data) > MaxImageBytes {
		return nil, 0, fmt.Errorf("oscodec: a picture file of %d bytes", len(data))
	}
	var factory, stream, dec, frame, rgba *comObject
	defer func() {
		// The reverse of the order they were made in: each holds the one
		// before it.
		for _, o := range []*comObject{rgba, frame, dec, stream, factory} {
			o.release()
		}
	}()
	if hr := coCreateInstance.call(uintptr(unsafe.Pointer(&clsidImagingFactory)), 0, clsctxInproc,
		uintptr(unsafe.Pointer(&iidImagingFactory)), uintptr(unsafe.Pointer(&factory))); failed(hr) {
		return nil, 0, &unsupportedError{fmt.Sprintf("the Windows Imaging Component is not available (HRESULT 0x%08X)", hr)}
	}
	// The decoder reads from a stream that outlives every call here, so the
	// file goes into memory of the system's own: a stream that grows as it
	// is written to.
	if hr := createStreamOnHGlobal.call(0, 1, uintptr(unsafe.Pointer(&stream))); failed(hr) {
		return nil, 0, mfErr("making a stream", hr)
	}
	var written uint32
	if hr := stream.call(slotStreamWrite, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)),
		uintptr(unsafe.Pointer(&written))); failed(hr) || int(written) != len(data) {
		return nil, 0, mfErr("filling a stream", hr)
	}
	if hr := stream.call(slotStreamSeek, 0, 0, 0); failed(hr) {
		return nil, 0, mfErr("rewinding a stream", hr)
	}
	if hr := factory.call(slotCreateDecoderFromStream, uintptr(unsafe.Pointer(stream)), 0, 0,
		uintptr(unsafe.Pointer(&dec))); failed(hr) {
		return nil, 0, imageErr("opening the picture", hr)
	}
	if hr := dec.call(slotGetFrame, 0, uintptr(unsafe.Pointer(&frame))); failed(hr) {
		return nil, 0, imageErr("reading the picture", hr)
	}
	var w, h uint32
	if hr := frame.call(slotGetSize, uintptr(unsafe.Pointer(&w)), uintptr(unsafe.Pointer(&h))); failed(hr) {
		return nil, 0, imageErr("measuring the picture", hr)
	}
	if err := checkImageSize(int64(w), int64(h)); err != nil {
		return nil, 0, err
	}
	if hr := wicConvertBitmapSource.call(uintptr(unsafe.Pointer(&pixelFormatRGBA)), uintptr(unsafe.Pointer(frame)),
		uintptr(unsafe.Pointer(&rgba))); failed(hr) {
		return nil, 0, imageErr("converting the picture", hr)
	}
	img := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	// The picture is decoded here, so this is where a missing or failing
	// codec shows.
	if hr := rgba.call(slotCopyPixels, 0, uintptr(img.Stride), uintptr(len(img.Pix)),
		uintptr(unsafe.Pointer(&img.Pix[0]))); failed(hr) {
		return nil, 0, imageErr("decoding the picture", hr)
	}
	return img, 1, nil
}
