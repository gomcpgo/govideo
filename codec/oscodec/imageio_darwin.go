//go:build darwin

package oscodec

// ImageIO and CoreGraphics, which decode the still picture formats that are
// a patent-pooled codec inside (HEIC is HEVC). They are bound apart from
// the codec frameworks, the first time a picture is decoded.

import (
	"fmt"
	"image"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

var (
	imageOnce    sync.Once
	imageLoadErr error

	cgImageSourceCreateWithData        func(data, options uintptr) uintptr
	cgImageSourceGetType               func(src uintptr) uintptr
	cgImageSourceCreateImageAtIndex    func(src uintptr, i int, options uintptr) uintptr
	cgImageSourceCopyPropertiesAtIndex func(src uintptr, i int, options uintptr) uintptr
	cgImageSourceGetStatusAtIndex      func(src uintptr, i int) int32
	cgImageGetWidth                    func(img uintptr) int
	cgImageGetHeight                   func(img uintptr) int
	cgImageGetAlphaInfo                func(img uintptr) uint32
	cgImageGetColorSpace               func(img uintptr) uintptr
	cgColorSpaceGetModel               func(space uintptr) int32
	cgColorSpaceUsesITUR2100TF         func(space uintptr) bool
	cgColorSpaceCreateWithName         func(name uintptr) uintptr
	cgBitmapContextCreate              func(data unsafe.Pointer, w, h, bits, stride int, space uintptr, info uint32) uintptr
	cgBitmapContextGetData             func(ctx uintptr) unsafe.Pointer
	cgBitmapContextGetBytesPerRow      func(ctx uintptr) int
	cgContextSetBlendMode              func(ctx uintptr, mode int32)
	cgContextDrawImage                 func(ctx uintptr, r cgRect, img uintptr)
	cfNumberGetValue                   func(n uintptr, typ int, value unsafe.Pointer) bool

	imageOrientationKey, colorSpaceSRGB uintptr
)

// cgRect mirrors CGRect.
type cgRect struct{ X, Y, W, H float64 }

// loadImageIO binds the picture frameworks, once.
func loadImageIO() error {
	if err := Load(); err != nil {
		return err
	}
	imageOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				imageLoadErr = fmt.Errorf("%w (%v)", ErrUnsupported, r)
			}
		}()
		open := func(name string) uintptr {
			h, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_GLOBAL)
			if err != nil {
				panic(err)
			}
			return h
		}
		cf, io, cg := open("CoreFoundation"), open("ImageIO"), open("CoreGraphics")
		bind := purego.RegisterLibFunc // panics on a missing symbol
		bind(&cfNumberGetValue, cf, "CFNumberGetValue")
		bind(&cgImageSourceCreateWithData, io, "CGImageSourceCreateWithData")
		bind(&cgImageSourceGetType, io, "CGImageSourceGetType")
		bind(&cgImageSourceCreateImageAtIndex, io, "CGImageSourceCreateImageAtIndex")
		bind(&cgImageSourceCopyPropertiesAtIndex, io, "CGImageSourceCopyPropertiesAtIndex")
		bind(&cgImageSourceGetStatusAtIndex, io, "CGImageSourceGetStatusAtIndex")
		bind(&cgImageGetWidth, cg, "CGImageGetWidth")
		bind(&cgImageGetHeight, cg, "CGImageGetHeight")
		bind(&cgImageGetAlphaInfo, cg, "CGImageGetAlphaInfo")
		bind(&cgImageGetColorSpace, cg, "CGImageGetColorSpace")
		bind(&cgColorSpaceGetModel, cg, "CGColorSpaceGetModel")
		bind(&cgColorSpaceUsesITUR2100TF, cg, "CGColorSpaceUsesITUR_2100TF")
		bind(&cgColorSpaceCreateWithName, cg, "CGColorSpaceCreateWithName")
		bind(&cgBitmapContextCreate, cg, "CGBitmapContextCreate")
		bind(&cgBitmapContextGetData, cg, "CGBitmapContextGetData")
		bind(&cgBitmapContextGetBytesPerRow, cg, "CGBitmapContextGetBytesPerRow")
		bind(&cgContextSetBlendMode, cg, "CGContextSetBlendMode")
		bind(&cgContextDrawImage, cg, "CGContextDrawImage")
		// value reads the object pointer stored in an exported constant.
		value := func(lib uintptr, name string) uintptr {
			p, err := purego.Dlsym(lib, name)
			if err != nil {
				panic(err)
			}
			return **(**uintptr)(unsafe.Pointer(&p))
		}
		imageOrientationKey = value(io, "kCGImagePropertyOrientation")
		colorSpaceSRGB = value(cg, "kCGColorSpaceSRGB")
	})
	return imageLoadErr
}

// DecodeImage decodes a still picture in a format the operating system
// reads and govideo does not: HEIC, and AVIF where the system has a decoder
// for it. The picture is the first one of the file, in 8 bits, with its
// transparency if it has any.
//
// The second result is the EXIF orientation still to be applied to the
// picture, 1 for none: ImageIO gives a picture as it is stored and says
// which way up it goes.
//
// The samples are those of the file's own colours where they are RGB of the
// standard range, with no conversion to another set of primaries, as a JPEG
// of the same camera is read. A picture of high dynamic range (PQ or HLG)
// is drawn by the system into sRGB.
//
// A system without a decoder for the picture gives an error that is
// ErrUnsupported.
func DecodeImage(data []byte) (image.Image, int, error) {
	if err := loadImageIO(); err != nil {
		return nil, 0, err
	}
	if len(data) == 0 || len(data) > MaxImageBytes {
		return nil, 0, fmt.Errorf("oscodec: a picture file of %d bytes", len(data))
	}
	file := cfDataCreate(0, unsafe.Pointer(&data[0]), len(data)) // a copy
	if file == 0 {
		return nil, 0, fmt.Errorf("oscodec: no memory for a picture file of %d bytes", len(data))
	}
	defer cfRelease(file)
	// ImageIO reads HEIC on every version of macOS this module runs on, and
	// AVIF since macOS 13, so a file it does not know is a file it cannot
	// read, not a codec the system lacks.
	src := cgImageSourceCreateWithData(file, 0)
	if src == 0 {
		return nil, 0, fmt.Errorf("oscodec: the system could not read the picture")
	}
	defer cfRelease(src)
	if cgImageSourceGetType(src) == 0 {
		return nil, 0, fmt.Errorf("oscodec: the system does not know the format of the picture")
	}
	orient := 1
	if props := cgImageSourceCopyPropertiesAtIndex(src, 0, 0); props != 0 {
		if n := cfDictionaryGetValue(props, imageOrientationKey); n != 0 {
			const kCFNumberSInt32Type = 3
			var v int32
			if cfNumberGetValue(n, kCFNumberSInt32Type, unsafe.Pointer(&v)) && v >= 1 && v <= 8 {
				orient = int(v)
			}
		}
		cfRelease(props)
	}
	img := cgImageSourceCreateImageAtIndex(src, 0, 0)
	if img == 0 {
		return nil, 0, fmt.Errorf("oscodec: the system could not read the picture")
	}
	defer cfRelease(img)
	w, h := cgImageGetWidth(img), cgImageGetHeight(img)
	if err := checkImageSize(int64(w), int64(h)); err != nil {
		return nil, 0, err
	}

	// The picture is drawn into a bitmap of the system's own, which makes
	// one layout of whatever the decoder gave: red first, 8 bits, the alpha
	// multiplied in (CoreGraphics draws into no other kind).
	const (
		alphaNone, alphaPremultipliedLast     = 0, 1 // CGImageAlphaInfo
		alphaNoneSkipLast, alphaNoneSkipFirst = 5, 6
		modelRGB                              = 1  // kCGColorSpaceModelRGB
		blendCopy                             = 17 // kCGBlendModeCopy
	)
	info, opaque := uint32(alphaPremultipliedLast), false
	switch cgImageGetAlphaInfo(img) {
	case alphaNone, alphaNoneSkipLast, alphaNoneSkipFirst:
		opaque = true
	}
	var ctx uintptr
	if space := cgImageGetColorSpace(img); space != 0 && cgColorSpaceGetModel(space) == modelRGB &&
		!cgColorSpaceUsesITUR2100TF(space) {
		ctx = cgBitmapContextCreate(nil, w, h, 8, 0, space, info)
	}
	if ctx == 0 {
		srgb := cgColorSpaceCreateWithName(colorSpaceSRGB)
		if srgb == 0 {
			return nil, 0, fmt.Errorf("oscodec: the system has no sRGB colour space")
		}
		ctx = cgBitmapContextCreate(nil, w, h, 8, 0, srgb, info)
		cfRelease(srgb)
	}
	if ctx == 0 {
		return nil, 0, fmt.Errorf("oscodec: the system could not make a bitmap of %dx%d", w, h)
	}
	defer cfRelease(ctx)
	mem, stride := cgBitmapContextGetData(ctx), cgBitmapContextGetBytesPerRow(ctx)
	if mem == nil || stride < 4*w {
		return nil, 0, fmt.Errorf("oscodec: the system could not make a bitmap of %dx%d", w, h)
	}
	px := unsafe.Slice((*byte)(mem), stride*h)

	// ImageIO decodes when the picture is drawn, and a picture it cannot
	// decode (a file cut short after its header) is drawn as nothing, with no
	// error. So the memory starts as a sample no drawing leaves behind: a
	// colour with no opacity, which a picture with the alpha multiplied in
	// cannot hold. Any of it left, or a sample that is not opaque in a
	// picture that has no transparency, is a picture that was not decoded.
	for i := 0; i+4 <= len(px); i += 4 {
		px[i], px[i+1], px[i+2], px[i+3] = 255, 255, 255, 0
	}
	cgContextSetBlendMode(ctx, blendCopy) // the picture replaces what the memory held
	cgContextDrawImage(ctx, cgRect{0, 0, float64(w), float64(h)}, img)
	// CGImageSourceStatus: 0 is complete, the rest (unexpected end of file,
	// invalid data, ...) are negative.
	if status := cgImageSourceGetStatusAtIndex(src, 0); status < 0 {
		return nil, 0, fmt.Errorf("oscodec: the system could not decode the picture (status %d)", status)
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		row := out.Pix[y*out.Stride : y*out.Stride+4*w]
		copy(row, px[y*stride:])
		for x := 0; x < len(row); x += 4 {
			if a := row[x+3]; a == 0 && row[x]|row[x+1]|row[x+2] != 0 || opaque && a != 255 {
				return nil, 0, fmt.Errorf("oscodec: the system could not decode the picture")
			}
		}
	}
	return out, orient, nil
}
