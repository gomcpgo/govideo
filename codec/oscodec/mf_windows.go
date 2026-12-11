//go:build windows && (amd64 || arm64)

package oscodec

// Media Foundation, reached through syscall: the libraries are loaded from
// the system directory, their functions and the methods of their COM objects
// are called by address, and no object of theirs is a Go object. The
// constants and the order of each interface's methods are those of the
// Windows SDK headers (mfapi.h, mfobjects.h, mftransform.h, wmcodecdsp.h,
// codecapi.h).
//
// The codecs are Media Foundation transforms (IMFTransform), and only the
// synchronous ones, which run in software: a sample goes in with
// ProcessInput and what it completes comes out with ProcessOutput, on the
// calling thread.

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// guid mirrors GUID.
type guid struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

// formatGUID is the subtype of a format known by a FOURCC or a wave format
// tag: mfapi.h's DEFINE_MEDIATYPE_GUID.
func formatGUID(tag uint32) guid {
	return guid{tag, 0, 0x10, [8]byte{0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}}
}

func le4(s string) uint32 {
	return uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24
}

var (
	mediaTypeAudio = formatGUID(le4("auds"))
	mediaTypeVideo = formatGUID(le4("vids"))

	audioFormatPCM   = formatGUID(1)
	audioFormatFloat = formatGUID(3)
	audioFormatAAC   = formatGUID(0x1610)

	videoFormatH264 = formatGUID(le4("H264"))
	videoFormatHEVC = formatGUID(le4("HEVC"))
	videoFormatNV12 = formatGUID(le4("NV12"))
	videoFormatP010 = formatGUID(le4("P010"))

	// Attributes of a media type.
	mtMajorType       = guid{0x48eba18e, 0xf8c9, 0x4687, [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	mtSubtype         = guid{0xf7e34c9a, 0x42e8, 0x4714, [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	mtAudioChannels   = guid{0x37e48bf5, 0x645e, 0x4c5b, [8]byte{0x89, 0xde, 0xad, 0xa9, 0xe2, 0x9b, 0x69, 0x6a}}
	mtAudioRate       = guid{0x5faeeae7, 0x0290, 0x4c31, [8]byte{0x9e, 0x8a, 0xc5, 0x34, 0xf6, 0x8d, 0x9d, 0xba}}
	mtAudioBits       = guid{0xf2deb57f, 0x40fa, 0x4764, [8]byte{0xaa, 0x33, 0xed, 0x4f, 0x2d, 0x1f, 0xf6, 0x69}}
	mtAudioBlockAlign = guid{0x322de230, 0x9eeb, 0x43bd, [8]byte{0xab, 0x7a, 0xff, 0x41, 0x22, 0x51, 0x54, 0x1d}}
	mtAudioBytesPerS  = guid{0x1aab75c8, 0xcfef, 0x451c, [8]byte{0xab, 0x95, 0xac, 0x03, 0x4b, 0x8e, 0x17, 0x31}}
	mtAACPayloadType  = guid{0xbfbabe79, 0x7434, 0x4d1c, [8]byte{0x94, 0xf0, 0x72, 0xa3, 0xb9, 0xe1, 0x71, 0x88}}
	mtAACProfileLevel = guid{0x7632f0e6, 0x9538, 0x4d61, [8]byte{0xac, 0xda, 0xea, 0x29, 0xc8, 0xc1, 0x44, 0x56}}
	mtUserData        = guid{0xb6bc765f, 0x4c3b, 0x40a4, [8]byte{0xbd, 0x51, 0x25, 0x35, 0xb6, 0x6f, 0xe0, 0x9d}}
	mtFrameSize       = guid{0x1652c33d, 0xd6b2, 0x4012, [8]byte{0xb8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xa3, 0x7d}}
	mtFrameRate       = guid{0xc459a2e8, 0x3d2c, 0x4e44, [8]byte{0xb1, 0x32, 0xfe, 0xe5, 0x15, 0x6c, 0x7b, 0xb0}}
	mtPixelAspect     = guid{0xc6376a1e, 0x8d0a, 0x4027, [8]byte{0xbe, 0x45, 0x6d, 0x9a, 0x0a, 0xd3, 0x9b, 0xb6}}
	mtInterlaceMode   = guid{0xe2724bb8, 0xe676, 0x4806, [8]byte{0xb4, 0xb2, 0xa8, 0xd6, 0xef, 0xb4, 0x4c, 0xcd}}
	mtAvgBitrate      = guid{0x20332624, 0xfb0d, 0x4d9e, [8]byte{0xbd, 0x0d, 0xcb, 0xf6, 0x78, 0x6c, 0x10, 0x2e}}
	mtMPEG2Profile    = guid{0xad76a80b, 0x2d5c, 0x4e0b, [8]byte{0xb3, 0x75, 0x64, 0xe5, 0x20, 0x13, 0x70, 0x36}}
	mtSequenceHeader  = guid{0x3c036de7, 0x3ad0, 0x4c9e, [8]byte{0x92, 0x16, 0xee, 0x6d, 0x6a, 0xc2, 0x1c, 0xb3}}
	mtDefaultStride   = guid{0x644b4e48, 0x1e02, 0x4516, [8]byte{0xb0, 0xeb, 0xc0, 0x1c, 0xa9, 0xd4, 0x9a, 0xc6}}
	mtMinimumAperture = guid{0xd7388766, 0x18fe, 0x48c6, [8]byte{0xa1, 0x77, 0xee, 0x89, 0x48, 0x67, 0xc8, 0xc4}}
	mtYUVMatrix       = guid{0x3e23d450, 0x2c75, 0x4d25, [8]byte{0xa0, 0x0e, 0xb9, 0x16, 0x70, 0xd1, 0x23, 0x27}}
	mtNominalRange    = guid{0xc21b8ee5, 0xb956, 0x4071, [8]byte{0x8d, 0xaf, 0x32, 0x5e, 0xdf, 0x5c, 0xab, 0x11}}

	// An attribute of a sample: it is a sync sample.
	sampleCleanPoint = guid{0x9cdf01d8, 0xa0f0, 0x43ba, [8]byte{0xb0, 0x77, 0xea, 0xa0, 0x6c, 0xbd, 0x72, 0x8a}}

	// The system's own transforms, by class (wmcodecdsp.h).
	clsidAACDecoder  = guid{0x32d186a7, 0x218f, 0x4c75, [8]byte{0x88, 0x76, 0xdd, 0x77, 0x27, 0x3a, 0x89, 0x99}}
	clsidAACEncoder  = guid{0x93af0c51, 0x2275, 0x45d2, [8]byte{0xa3, 0x5b, 0xf2, 0xba, 0x21, 0xca, 0xed, 0x00}}
	clsidH264Decoder = guid{0x62ce7e72, 0x4c71, 0x4d20, [8]byte{0xb1, 0x5d, 0x45, 0x28, 0x31, 0xa8, 0x7d, 0x9d}}
	clsidH264Encoder = guid{0x6ca50344, 0x051a, 0x4ded, [8]byte{0x97, 0x79, 0xa4, 0x33, 0x05, 0x16, 0x5e, 0x35}}

	// An attribute of a decoder: CODECAPI_AVLowLatencyMode.
	lowLatency = guid{0x9c27891a, 0xed7a, 0x40e1, [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}

	categoryVideoDecoder = guid{0xd6c02d4b, 0x6833, 0x45b4, [8]byte{0x97, 0x1a, 0x05, 0xa4, 0xb0, 0x4b, 0xab, 0x91}}

	iidTransform = guid{0xbf94c121, 0x5b05, 0x4e6f, [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}
	iidCodecAPI  = guid{0x901db4c7, 0x31ce, 0x41a2, [8]byte{0x85, 0xdc, 0x8f, 0xa0, 0xbf, 0x41, 0xb8, 0xda}}
)

const (
	mfVersion     = 0x0002<<16 | 0x0070 // MF_VERSION
	mfStartupLite = 1                   // no sockets

	hrNotAccepting  = 0xC00D36B5 // MF_E_NOTACCEPTING
	hrNoMoreTypes   = 0xC00D36B9 // MF_E_NO_MORE_TYPES
	hrStreamChange  = 0xC00D6D61 // MF_E_TRANSFORM_STREAM_CHANGE
	hrNeedMoreInput = 0xC00D6D72 // MF_E_TRANSFORM_NEED_MORE_INPUT

	msgFlush         = 0          // MFT_MESSAGE_COMMAND_FLUSH
	msgDrain         = 1          // MFT_MESSAGE_COMMAND_DRAIN
	msgBeginStream   = 0x10000000 // MFT_MESSAGE_NOTIFY_BEGIN_STREAMING
	msgEndOfStream   = 0x10000002 // MFT_MESSAGE_NOTIFY_END_OF_STREAM
	msgStartOfStream = 0x10000003 // MFT_MESSAGE_NOTIFY_START_OF_STREAM

	outputProvidesSamples = 0x100 // MFT_OUTPUT_STREAM_PROVIDES_SAMPLES

	enumSyncMFT       = 0x01 // MFT_ENUM_FLAG_SYNCMFT
	enumSortAndFilter = 0x40 // MFT_ENUM_FLAG_SORTANDFILTER

	clsctxInproc = 1
)

// Method numbers in the interfaces' tables, IUnknown's three first.
const (
	slotQueryInterface = 0
	slotAddRef         = 1
	slotRelease        = 2

	// IMFAttributes, which a media type, a sample and an activation object
	// all begin with.
	slotGetUINT32  = 7
	slotGetUINT64  = 8
	slotGetGUID    = 10
	slotGetBlobLen = 14
	slotGetBlob    = 15
	slotSetUINT32  = 21
	slotSetUINT64  = 22
	slotSetGUID    = 24
	slotSetBlob    = 26

	// IMFActivate.
	slotActivateObject = 33

	// IMFSample.
	slotGetSampleTime      = 35
	slotSetSampleTime      = 36
	slotSetSampleDuration  = 38
	slotConvertToContiguos = 41
	slotAddBuffer          = 42

	// IMFMediaBuffer.
	slotLock             = 3
	slotUnlock           = 4
	slotSetCurrentLength = 6

	// IMFTransform.
	slotGetOutputStreamInfo    = 7
	slotGetAttributes          = 8
	slotGetOutputAvailableType = 14
	slotSetInputType           = 15
	slotSetOutputType          = 16
	slotGetOutputCurrentType   = 18
	slotProcessMessage         = 23
	slotProcessInput           = 24
	slotProcessOutput          = 25

	// ICodecAPI.
	slotCodecSetValue = 9
)

// comObject is a COM object: C memory that begins with the address of its
// table of methods. One is only ever held by pointer, and the collector
// leaves a pointer out of its own memory alone.
type comObject struct {
	methods *[64]uintptr
}

// call calls a method of the object by its number and returns the HRESULT.
// An argument that is the address of a Go variable is written at the call,
// as uintptr(unsafe.Pointer(&v)): the directive keeps what such an argument
// points to alive and in place through the call.
//
//go:uintptrescapes
func (o *comObject) call(slot int, args ...uintptr) uint32 {
	var a [10]uintptr
	a[0] = uintptr(unsafe.Pointer(o))
	n := 1 + copy(a[1:], args)
	r, _, _ := syscall.SyscallN(o.methods[slot], a[:n]...)
	return uint32(r)
}

// release drops one reference; a nil object has none.
func (o *comObject) release() {
	if o != nil {
		o.call(slotRelease)
	}
}

// proc is a function of a system library.
type proc uintptr

//go:uintptrescapes
func (p proc) call(args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(uintptr(p), args...)
	return uint32(r)
}

var (
	loadOnce sync.Once
	loadErr  error

	mfCreateMediaType, mfCreateSample, mfCreateMemoryBuffer, mfTEnumEx proc
	coCreateInstance, coTaskMemFree                                    proc
)

// systemProcs loads a library from the system directory, and from nowhere
// else, and finds functions in it.
func systemProcs(dll string, names []string, into []*proc) error {
	const searchSystem32 = 0x800 // LOAD_LIBRARY_SEARCH_SYSTEM32
	name, err := syscall.UTF16PtrFromString(dll)
	if err != nil {
		return err
	}
	// kernel32.dll is a known library: the loader takes it from the system
	// directory whatever the search path is.
	load := syscall.NewLazyDLL("kernel32.dll").NewProc("LoadLibraryExW")
	if err := load.Find(); err != nil {
		return err
	}
	h, _, errno := load.Call(uintptr(unsafe.Pointer(name)), 0, searchSystem32)
	if h == 0 {
		return fmt.Errorf("%s: %w", dll, errno)
	}
	for i, n := range names {
		addr, err := syscall.GetProcAddress(syscall.Handle(h), n)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", dll, n, err)
		}
		*into[i] = proc(addr)
	}
	return nil
}

// Load starts Media Foundation and reports whether it could: an edition of
// Windows without the media features (the N editions, Server without the
// feature installed) has none of it. It is safe to call from several
// goroutines, and its work is done once.
func Load() error {
	loadOnce.Do(func() {
		var startup, mtaUsage proc
		for _, l := range []struct {
			dll   string
			names []string
			into  []*proc
		}{
			{"combase.dll", []string{"CoIncrementMTAUsage", "CoCreateInstance", "CoTaskMemFree"},
				[]*proc{&mtaUsage, &coCreateInstance, &coTaskMemFree}},
			{"mfplat.dll", []string{"MFStartup", "MFCreateMediaType", "MFCreateSample", "MFCreateMemoryBuffer", "MFTEnumEx"},
				[]*proc{&startup, &mfCreateMediaType, &mfCreateSample, &mfCreateMemoryBuffer, &mfTEnumEx}},
		} {
			if err := systemProcs(l.dll, l.names, l.into); err != nil {
				loadErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
				return
			}
		}
		// Goroutines move between threads, and none of them can be asked to
		// initialise COM and stay. This keeps the multithreaded apartment in
		// being for the life of the process, and every thread that has not
		// chosen an apartment of its own is in it.
		var cookie uintptr
		if hr := mtaUsage.call(uintptr(unsafe.Pointer(&cookie))); failed(hr) {
			loadErr = fmt.Errorf("%w (%v)", ErrUnsupported, mfErr("entering the COM apartment", hr))
			return
		}
		if hr := startup.call(mfVersion, mfStartupLite); failed(hr) {
			loadErr = fmt.Errorf("%w (%v)", ErrUnsupported, mfErr("starting Media Foundation", hr))
		}
	})
	return loadErr
}

func failed(hr uint32) bool { return hr&0x80000000 != 0 }

// mfErr is the error of a call that returned a failing HRESULT.
func mfErr(what string, hr uint32) error {
	return fmt.Errorf("oscodec: %s failed (HRESULT 0x%08X)", what, hr)
}

// --- media types --------------------------------------------------------------

// attr is one attribute to set on a media type: a number of 32 or 64 bits, a
// GUID or a block of bytes.
type attr struct {
	key  *guid
	kind int
	n    uint64
	g    *guid
	blob []byte
}

func a32(key *guid, v uint32) attr { return attr{key: key, kind: 0, n: uint64(v)} }
func a64(key *guid, hi, lo uint32) attr {
	return attr{key: key, kind: 1, n: uint64(hi)<<32 | uint64(lo)}
}
func aGUID(key, v *guid) attr        { return attr{key: key, kind: 2, g: v} }
func aBlob(key *guid, v []byte) attr { return attr{key: key, kind: 3, blob: v} }

// newMediaType makes a media type with the attributes given.
func newMediaType(attrs ...attr) (*comObject, error) {
	var mt *comObject
	if hr := mfCreateMediaType.call(uintptr(unsafe.Pointer(&mt))); failed(hr) {
		return nil, mfErr("creating a media type", hr)
	}
	for _, a := range attrs {
		var hr uint32
		switch a.kind {
		case 0:
			hr = mt.call(slotSetUINT32, uintptr(unsafe.Pointer(a.key)), uintptr(a.n))
		case 1:
			hr = mt.call(slotSetUINT64, uintptr(unsafe.Pointer(a.key)), uintptr(a.n))
		case 2:
			hr = mt.call(slotSetGUID, uintptr(unsafe.Pointer(a.key)), uintptr(unsafe.Pointer(a.g)))
		case 3:
			if len(a.blob) == 0 {
				continue
			}
			hr = mt.call(slotSetBlob, uintptr(unsafe.Pointer(a.key)), uintptr(unsafe.Pointer(&a.blob[0])), uintptr(len(a.blob)))
		}
		if failed(hr) {
			mt.release()
			return nil, mfErr("describing a media type", hr)
		}
	}
	return mt, nil
}

// get32 reads a 32-bit attribute; ok is false when the object has none.
func get32(o *comObject, key *guid) (v uint32, ok bool) {
	hr := o.call(slotGetUINT32, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return v, !failed(hr)
}

// get64 reads a 64-bit attribute as its two halves, the way a size or a
// ratio is packed.
func get64(o *comObject, key *guid) (hi, lo uint32, ok bool) {
	var v uint64
	hr := o.call(slotGetUINT64, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return uint32(v >> 32), uint32(v), !failed(hr)
}

func getGUID(o *comObject, key *guid) (v guid, ok bool) {
	hr := o.call(slotGetGUID, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return v, !failed(hr)
}

// getBlob reads an attribute that is a block of bytes, of at most limit.
func getBlob(o *comObject, key *guid, limit int) []byte {
	var n uint32
	if hr := o.call(slotGetBlobLen, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&n))); failed(hr) || n == 0 || int(n) > limit {
		return nil
	}
	b := make([]byte, n)
	if hr := o.call(slotGetBlob, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&b[0])), uintptr(n), 0); failed(hr) {
		return nil
	}
	return b
}

// --- samples --------------------------------------------------------------------

// sample is an IMFSample with one buffer of memory.
type sample struct {
	s, buf *comObject
	size   int
}

// newSample makes a sample that holds size bytes.
func newSample(size int) (sample, error) {
	var s sample
	if hr := mfCreateSample.call(uintptr(unsafe.Pointer(&s.s))); failed(hr) {
		return sample{}, mfErr("creating a sample", hr)
	}
	if hr := mfCreateMemoryBuffer.call(uintptr(size), uintptr(unsafe.Pointer(&s.buf))); failed(hr) {
		s.release()
		return sample{}, mfErr(fmt.Sprintf("allocating a buffer of %d bytes", size), hr)
	}
	if hr := s.s.call(slotAddBuffer, uintptr(unsafe.Pointer(s.buf))); failed(hr) {
		s.release()
		return sample{}, mfErr("filling a sample", hr)
	}
	s.size = size
	return s, nil
}

func (s *sample) release() {
	s.buf.release()
	s.s.release()
	s.s, s.buf, s.size = nil, nil, 0
}

// write makes p the contents of the sample, which must hold as much.
func (s *sample) write(p []byte) error {
	var mem *byte
	if hr := s.buf.call(slotLock, uintptr(unsafe.Pointer(&mem)), 0, 0); failed(hr) {
		return mfErr("locking a buffer", hr)
	}
	copy(unsafe.Slice(mem, s.size), p)
	s.buf.call(slotUnlock)
	if hr := s.buf.call(slotSetCurrentLength, uintptr(len(p))); failed(hr) {
		return mfErr("sizing a buffer", hr)
	}
	return nil
}

// setTime sets the sample's time and duration, in units of 100 ns.
func (s *sample) setTime(t, d int64) {
	s.s.call(slotSetSampleTime, uintptr(t))
	if d > 0 {
		s.s.call(slotSetSampleDuration, uintptr(d))
	}
}

// read calls use with the bytes of a sample a transform filled; they are
// valid only until use returns. The sample may be one the transform made,
// of several buffers.
func read(s *comObject, use func(p []byte)) error {
	var buf *comObject
	if hr := s.call(slotConvertToContiguos, uintptr(unsafe.Pointer(&buf))); failed(hr) {
		return mfErr("reading a sample", hr)
	}
	defer buf.release()
	var mem *byte
	var n uint32
	if hr := buf.call(slotLock, uintptr(unsafe.Pointer(&mem)), 0, uintptr(unsafe.Pointer(&n))); failed(hr) {
		return mfErr("locking a buffer", hr)
	}
	if n > 0 {
		use(unsafe.Slice(mem, n))
	}
	buf.call(slotUnlock)
	return nil
}

// --- transforms -----------------------------------------------------------------

// transform is an IMFTransform with one input and one output stream.
type transform struct {
	mft *comObject
	// out is the sample output is written to, unless the transform brings
	// its own (provides).
	out      sample
	provides bool
}

// outputBuffer mirrors MFT_OUTPUT_DATA_BUFFER.
type outputBuffer struct {
	streamID uint32
	sample   *comObject
	status   uint32
	events   *comObject
}

// newTransform makes the system's transform of a class.
func newTransform(class *guid) (*transform, error) {
	t := &transform{}
	if hr := coCreateInstance.call(uintptr(unsafe.Pointer(class)), 0, clsctxInproc,
		uintptr(unsafe.Pointer(&iidTransform)), uintptr(unsafe.Pointer(&t.mft))); failed(hr) {
		return nil, mfErr("opening a system codec", hr)
	}
	return t, nil
}

// findTransform makes the first synchronous transform of a category that
// takes a format, which is how a codec that is installed apart from Windows
// (the HEVC extension) is found.
func findTransform(category, major, subtype *guid) (*transform, error) {
	in := [2]guid{*major, *subtype} // MFT_REGISTER_TYPE_INFO
	var list **comObject
	var count uint32
	// The category is a GUID passed by value: by address on amd64, and in
	// two registers on arm64.
	const flags = enumSyncMFT | enumSortAndFilter
	var hr uint32
	if runtime.GOARCH == "arm64" {
		w := *(*[2]uintptr)(unsafe.Pointer(category))
		hr = mfTEnumEx.call(w[0], w[1], flags, uintptr(unsafe.Pointer(&in)), 0,
			uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&count)))
	} else {
		hr = mfTEnumEx.call(uintptr(unsafe.Pointer(category)), flags, uintptr(unsafe.Pointer(&in)), 0,
			uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&count)))
	}
	if failed(hr) {
		return nil, mfErr("looking for a system codec", hr)
	}
	if list == nil {
		return nil, ErrUnsupported
	}
	defer coTaskMemFree.call(uintptr(unsafe.Pointer(list)))
	found := unsafe.Slice(list, count)
	defer func() {
		for _, a := range found {
			a.release()
		}
	}()
	for _, a := range found {
		t := &transform{}
		if hr := a.call(slotActivateObject, uintptr(unsafe.Pointer(&iidTransform)), uintptr(unsafe.Pointer(&t.mft))); !failed(hr) {
			return t, nil
		}
	}
	return nil, ErrUnsupported
}

func (t *transform) close() {
	t.out.release()
	t.mft.release()
	t.mft = nil
}

func (t *transform) message(msg uint32) uint32 {
	return t.mft.call(slotProcessMessage, uintptr(msg), 0)
}

// setInput and setOutput give the transform a media type, and release it.
func (t *transform) setInput(mt *comObject) uint32 {
	defer mt.release()
	return t.mft.call(slotSetInputType, 0, uintptr(unsafe.Pointer(mt)), 0)
}

func (t *transform) setOutput(mt *comObject) uint32 {
	defer mt.release()
	return t.mft.call(slotSetOutputType, 0, uintptr(unsafe.Pointer(mt)), 0)
}

var errNoOutput = errors.New("oscodec: the system codec has no output format that can be used")

// chooseOutput sets the first of the output types the transform offers
// that accept returns true for, and returns it for its attributes to be
// read; the caller releases it.
func (t *transform) chooseOutput(accept func(mt *comObject) bool) (*comObject, error) {
	for i := 0; i < 1000; i++ {
		var mt *comObject
		hr := t.mft.call(slotGetOutputAvailableType, 0, uintptr(i), uintptr(unsafe.Pointer(&mt)))
		if hr == hrNoMoreTypes {
			break
		}
		if failed(hr) {
			return nil, mfErr("listing a codec's output formats", hr)
		}
		if !accept(mt) {
			mt.release()
			continue
		}
		if hr := t.mft.call(slotSetOutputType, 0, uintptr(unsafe.Pointer(mt)), 0); failed(hr) {
			mt.release()
			return nil, mfErr("setting a codec's output format", hr)
		}
		return mt, nil
	}
	return nil, errNoOutput
}

// outputType returns the output type in use; the caller releases it.
func (t *transform) outputType() *comObject {
	var mt *comObject
	t.mft.call(slotGetOutputCurrentType, 0, uintptr(unsafe.Pointer(&mt)))
	return mt
}

// prepare reads how the transform wants its output samples, once its types
// are set, and makes the one sample output is written to: of at least
// atLeast bytes.
func (t *transform) prepare(atLeast int) error {
	var info struct{ flags, size, alignment uint32 }
	if hr := t.mft.call(slotGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&info))); failed(hr) {
		return mfErr("asking a codec for its output buffers", hr)
	}
	t.provides = info.flags&outputProvidesSamples != 0
	t.out.release()
	if t.provides {
		return nil
	}
	const limit = 1 << 28
	if info.size > limit {
		return fmt.Errorf("oscodec: the system codec asks for output buffers of %d bytes", info.size)
	}
	var err error
	t.out, err = newSample(max(int(info.size), atLeast))
	return err
}

// input gives the transform a sample. hrNotAccepting says that output must
// be taken first.
func (t *transform) input(s *sample) uint32 {
	return t.mft.call(slotProcessInput, 0, uintptr(unsafe.Pointer(s.s)), 0)
}

// output asks for one sample of output and calls use with it. It returns
// the HRESULT: hrNeedMoreInput when there is nothing to give, and
// hrStreamChange when the output type must be set again. The sample is the
// transform's own when it provides them, and else t.out; either way it is
// not to be used after use returns.
func (t *transform) output(use func(s *comObject) error) (uint32, error) {
	var b outputBuffer
	if !t.provides {
		t.out.buf.call(slotSetCurrentLength, 0)
		b.sample = t.out.s
	}
	var status uint32
	hr := t.mft.call(slotProcessOutput, 0, 1, uintptr(unsafe.Pointer(&b)), uintptr(unsafe.Pointer(&status)))
	b.events.release()
	var err error
	if !failed(hr) && b.sample != nil {
		err = use(b.sample)
	}
	if t.provides {
		b.sample.release()
	}
	return hr, err
}
