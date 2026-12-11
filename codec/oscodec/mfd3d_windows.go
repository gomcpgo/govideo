//go:build windows && (amd64 || arm64)

package oscodec

// Decoding on the graphics processor. The decoders of Windows are the same
// transforms either way: one that says it knows Direct3D 11 (MF_SA_D3D11_AWARE)
// and is handed a device manager decodes with the video decoder of that
// device (DXVA), and gives its pictures as textures in samples of its own.
//
// A transform that has the device is still free to give a picture in memory,
// and one that does is read as it always was. A stream it refuses because of
// the device (a picture too large for the graphics processor) is given to a
// transform without one (mfVideoDecoder.open).
//
// The decoder has a fixed number of those textures, and waits without end
// for one to come back when all are out. It is asked for a few more than it
// needs (MF_SA_MINIMUM_OUTPUT_SAMPLE_COUNT), and that many pictures may keep
// theirs; the rest are copied, on the graphics processor, into staging
// textures of the decoder's own, and the decoder's given back.
//
// To be read, a picture has to be in a staging texture, and that copy is what
// costs: on an integrated adapter it took two thirds of the time of a
// picture of 2160 lines (SPEC §14.1). So a picture is copied when it is
// read, and one that is dropped unread, as every picture before a cut is and
// three in four of a clip shown at a quarter of its rate, is never copied.
// Only when pictures are being read one after another is each copied as soon
// as it is decoded: the copy is queued, like the decoding before it, and the
// graphics processor then does both while the processor is busy with the
// picture before.
//
// The constants and the order of each interface's methods are those of the
// Windows SDK headers (d3d11.h, d3d10.h, dxgi.h, mfobjects.h, mftransform.h,
// winerror.h).

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"unsafe"
)

var (
	iidMultithread  = guid{0x9b7e4e00, 0x342c, 0x4106, [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}} // ID3D10Multithread
	iidDXGIBuffer   = guid{0xe7174cfa, 0x1c9e, 0x48b1, [8]byte{0x88, 0x66, 0x62, 0x62, 0x26, 0xbf, 0xc2, 0x58}} // IMFDXGIBuffer
	iidTexture2D    = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}} // ID3D11Texture2D
	iidDXGIFactory1 = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}} // IDXGIFactory1

	// An attribute of a transform: it can decode on a Direct3D 11 device.
	d3d11Aware = guid{0x206b4fc8, 0xfcf9, 0x4c51, [8]byte{0xaf, 0xe3, 0x97, 0x64, 0x36, 0x9e, 0x33, 0xa0}}
	// Attributes a transform is given: how many output samples it is to have
	// beyond its own needs (MF_SA_MINIMUM_OUTPUT_SAMPLE_COUNT, and the same
	// for progressive streams).
	minimumSamples            = guid{0x851745d5, 0xc3d6, 0x476d, [8]byte{0x95, 0x27, 0x49, 0x8e, 0xf2, 0xd1, 0x0d, 0x18}}
	minimumSamplesProgressive = guid{0x0f5523a5, 0x1cb2, 0x47c5, [8]byte{0xa5, 0x50, 0x2e, 0xeb, 0x84, 0xb4, 0xd1, 0x4a}}
)

const (
	msgSetD3DManager = 2 // MFT_MESSAGE_SET_D3D_MANAGER

	slotEnumAdapters1           = 12 // IDXGIFactory1
	slotAdapterGetDesc1         = 10 // IDXGIAdapter1
	slotSetMultithreadProtected = 5  // ID3D10Multithread
	slotResetDevice             = 7  // IMFDXGIDeviceManager
	slotGetResource             = 3  // IMFDXGIBuffer
	slotGetSubresourceIndex     = 4  // IMFDXGIBuffer
	slotCreateTexture2D         = 5  // ID3D11Device
	slotGetDeviceRemovedReason  = 39 // ID3D11Device
	slotGetDesc                 = 10 // ID3D11Texture2D
	slotMap                     = 14 // ID3D11DeviceContext
	slotUnmap                   = 15 // ID3D11DeviceContext
	slotCopySubresourceRegion   = 46 // ID3D11DeviceContext

	formatNV12 = 103 // DXGI_FORMAT_NV12
	formatP010 = 104 // DXGI_FORMAT_P010
)

// device is a Direct3D 11 device with the manager that decoders are handed
// it through. It is never released: a picture may outlive the decoder that
// made it, and its texture is read through the device's context.
type device struct {
	manager, dev, ctx *comObject // IMFDXGIDeviceManager, ID3D11Device, ID3D11DeviceContext
}

// graphics is the device the decoders of the process share.
var graphics struct {
	sync.Mutex
	tried  bool
	device *device // nil when none could be made
}

// adapterDesc mirrors DXGI_ADAPTER_DESC1.
type adapterDesc struct {
	description                [128]uint16
	vendor, id, subsystem, rev uint32
	video, system, shared      uintptr
	luid                       [8]byte
	flags                      uint32
}

// graphicsDevice returns the device, which is made at the first call, or nil
// on a machine that has none to decode with. It is the device of the first
// adapter the system lists, which is what a program that does not choose is
// given: on a laptop with two, the integrated one where this was tried.
// An adapter that is the system's renderer in software (what a machine
// without a graphics processor has, and a remote session may) is no use: it
// has no video decoder.
//
// GOVIDEO_MF_ADAPTER numbers another adapter, from 0: for tests, and for
// finding out which adapter a fault belongs to.
func graphicsDevice() *device {
	graphics.Lock()
	defer graphics.Unlock()
	if !graphics.tried {
		graphics.tried = true
		graphics.device = newDevice()
	}
	return graphics.device
}

func newDevice() *device {
	var create, createManager, createFactory proc
	if systemProcs("d3d11.dll", []string{"D3D11CreateDevice"}, []*proc{&create}) != nil ||
		systemProcs("mfplat.dll", []string{"MFCreateDXGIDeviceManager"}, []*proc{&createManager}) != nil ||
		systemProcs("dxgi.dll", []string{"CreateDXGIFactory1"}, []*proc{&createFactory}) != nil {
		return nil
	}
	const (
		driverUnknown   = 0     // D3D_DRIVER_TYPE_UNKNOWN: the adapter given
		videoSupport    = 0x800 // D3D11_CREATE_DEVICE_VIDEO_SUPPORT
		sdkVersion      = 7     // D3D11_SDK_VERSION
		adapterSoftware = 2     // DXGI_ADAPTER_FLAG_SOFTWARE
	)
	n, err := strconv.Atoi(os.Getenv("GOVIDEO_MF_ADAPTER"))
	if err != nil || n < 0 {
		n = 0
	}
	var factory, adapter *comObject
	if failed(createFactory.call(uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))) {
		return nil
	}
	hr := factory.call(slotEnumAdapters1, uintptr(n), uintptr(unsafe.Pointer(&adapter)))
	factory.release()
	if failed(hr) {
		return nil
	}
	defer adapter.release()
	var desc adapterDesc
	if failed(adapter.call(slotAdapterGetDesc1, uintptr(unsafe.Pointer(&desc)))) {
		return nil
	}
	if desc.flags&adapterSoftware != 0 {
		return nil
	}
	g := &device{}
	var level uint32
	if hr := create.call(uintptr(unsafe.Pointer(adapter)), driverUnknown, 0, videoSupport, 0, 0, sdkVersion,
		uintptr(unsafe.Pointer(&g.dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&g.ctx))); failed(hr) {
		return nil
	}
	ok := false
	defer func() {
		if !ok {
			g.manager.release()
			g.ctx.release()
			g.dev.release()
		}
	}()
	// The decoder uses the device from threads of its own.
	var mt *comObject
	if hr := g.dev.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidMultithread)), uintptr(unsafe.Pointer(&mt))); failed(hr) {
		return nil
	}
	mt.call(slotSetMultithreadProtected, 1)
	mt.release()
	var token uint32
	if hr := createManager.call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&g.manager))); failed(hr) {
		return nil
	}
	if hr := g.manager.call(slotResetDevice, uintptr(unsafe.Pointer(g.dev)), uintptr(token)); failed(hr) {
		return nil
	}
	ok = true
	return g
}

// lost reports whether the system has taken the device away, as it does when
// the driver is replaced or stops answering. Such a device is forgotten, so
// that the next decoder is given a new one; what was being decoded on it is
// not recovered.
func (g *device) lost() bool {
	if !failed(g.dev.call(slotGetDeviceRemovedReason)) {
		return false
	}
	graphics.Lock()
	if graphics.device == g {
		graphics.device, graphics.tried = nil, false
	}
	graphics.Unlock()
	return true
}

// failure is the error of a call on the device that returned a failing
// HRESULT, which says so when the cause is that the device is gone.
func (g *device) failure(what string, hr uint32) error {
	if g.lost() {
		return fmt.Errorf("oscodec: %s failed: the graphics device was lost (HRESULT 0x%08X)", what, hr)
	}
	return mfErr(what, hr)
}

// useGraphics hands a transform the device manager, before its types are
// set, and returns the device if the transform took it: it then decodes on
// the graphics processor what that can decode. GOVIDEO_MF_GPU=0 in the
// environment keeps every decoder of the process in software, to find out
// whether a fault is the graphics driver's.
func (t *transform) useGraphics() *device {
	if os.Getenv("GOVIDEO_MF_GPU") == "0" {
		return nil
	}
	var own *comObject
	if hr := t.mft.call(slotGetAttributes, uintptr(unsafe.Pointer(&own))); failed(hr) || own == nil {
		return nil
	}
	aware, _ := get32(own, &d3d11Aware)
	own.release()
	if aware == 0 {
		return nil
	}
	g := graphicsDevice()
	if g == nil {
		return nil
	}
	if failed(t.mft.call(slotProcessMessage, msgSetD3DManager, uintptr(unsafe.Pointer(g.manager)))) {
		return nil
	}
	return g
}

// askSamples asks a transform that decodes on the device for n output
// samples more than it needs for itself, which are those that may be out at
// once without the transform waiting for one, and reports whether it took
// the request. It is made before the transform's types are set.
func (t *transform) askSamples(n int) bool {
	var own *comObject
	if hr := t.mft.call(slotGetAttributes, uintptr(unsafe.Pointer(&own))); failed(hr) || own == nil {
		return false
	}
	defer own.release()
	// One count is for a stream of frames and the other for one of fields.
	return !failed(own.call(slotSetUINT32, uintptr(unsafe.Pointer(&minimumSamples)), uintptr(n))) &&
		!failed(own.call(slotSetUINT32, uintptr(unsafe.Pointer(&minimumSamplesProgressive)), uintptr(n)))
}

// textureDesc mirrors D3D11_TEXTURE2D_DESC.
type textureDesc struct {
	width, height, mips, array, format uint32
	sampleCount, sampleQuality         uint32
	usage, bind, cpuAccess, misc       uint32
}

// texture is a staging texture: one the processor can read.
type texture struct {
	t    *comObject
	g    *device
	desc textureDesc
}

// isTexture reports whether a sample the decoder gave holds a texture, and
// not a picture in memory.
func isTexture(s *comObject) bool {
	var buf, dxgi *comObject
	if hr := s.call(slotConvertToContiguos, uintptr(unsafe.Pointer(&buf))); failed(hr) {
		return false
	}
	defer buf.release()
	if hr := buf.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidDXGIBuffer)), uintptr(unsafe.Pointer(&dxgi))); failed(hr) {
		return false
	}
	dxgi.release()
	return true
}

// stage queues a copy of the texture of a sample the decoder gave, a texture
// of device g, into a staging texture, and returns that. The decoder's mutex
// is held.
func (d *mfVideoDecoder) stage(g *device, s *comObject) (st texture, err error) {
	var buf, dxgi, tex *comObject
	if hr := s.call(slotConvertToContiguos, uintptr(unsafe.Pointer(&buf))); failed(hr) {
		return texture{}, mfErr("reading a sample", hr)
	}
	defer buf.release()
	if hr := buf.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidDXGIBuffer)), uintptr(unsafe.Pointer(&dxgi))); failed(hr) {
		return texture{}, mfErr("reading a texture", hr)
	}
	defer dxgi.release()
	if hr := dxgi.call(slotGetResource, uintptr(unsafe.Pointer(&iidTexture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) {
		return texture{}, g.failure("reading a texture", hr)
	}
	defer tex.release()
	// The decoder's textures are the layers of one array.
	var index uint32
	dxgi.call(slotGetSubresourceIndex, uintptr(unsafe.Pointer(&index)))
	var from textureDesc
	tex.call(slotGetDesc, uintptr(unsafe.Pointer(&from)))
	const (
		usageStaging = 3       // D3D11_USAGE_STAGING
		cpuRead      = 0x20000 // D3D11_CPU_ACCESS_READ
		limit        = 1 << 15
	)
	if from.width < 1 || from.height < 1 || from.width > limit || from.height > limit {
		return texture{}, errors.New("oscodec: the decoder gave a texture of no size")
	}
	st.g = g
	st.desc = textureDesc{width: from.width, height: from.height, mips: 1, array: 1, format: from.format,
		sampleCount: 1, usage: usageStaging, cpuAccess: cpuRead}
	for n := len(d.stages); n > 0 && st.t == nil; n = len(d.stages) {
		last := d.stages[n-1]
		d.stages = d.stages[:n-1]
		if last.desc == st.desc && last.g == g {
			st.t = last.t
		} else {
			last.t.release() // of a picture size the stream has left
		}
	}
	if st.t == nil {
		if hr := g.dev.call(slotCreateTexture2D, uintptr(unsafe.Pointer(&st.desc)), 0, uintptr(unsafe.Pointer(&st.t))); failed(hr) {
			return texture{}, g.failure("making a texture to read pictures from", hr)
		}
	}
	g.ctx.call(slotCopySubresourceRegion, uintptr(unsafe.Pointer(st.t)), 0, 0, 0, 0,
		uintptr(unsafe.Pointer(tex)), uintptr(index), 0)
	return st, nil
}

// read calls use with the two planes of the picture in a staging texture,
// from the picture's first row and sample on, and the length of a row in
// bytes. It waits for the graphics processor to have decoded the picture.
// The planes are valid until use returns.
func (x texture) read(l *layout, use func(y, c []byte, stride int)) error {
	bytes := 1
	if l.deep {
		bytes = 2
	}
	if want := uint32(formatNV12 + bytes - 1); x.desc.format != want {
		return errors.New("oscodec: a decoded texture is not of the format the decoder stated")
	}
	const mapRead = 1 // D3D11_MAP_READ
	var m struct {
		data            *byte
		rowPitch, depth uint32
	}
	ctx := x.g.ctx
	if hr := ctx.call(slotMap, uintptr(unsafe.Pointer(x.t)), 0, mapRead, 0, uintptr(unsafe.Pointer(&m))); failed(hr) {
		return x.g.failure("reading a decoded texture", hr)
	}
	defer ctx.call(slotUnmap, uintptr(unsafe.Pointer(x.t)), 0)
	// Two planes, as in a buffer of memory: the rows of luma, then half as
	// many of the two chroma interleaved.
	pitch, rows := int(m.rowPitch), int(x.desc.height)
	need := max(l.x+l.w, l.x/2*2+(l.w+1)/2*2) * bytes
	if m.data == nil || pitch < need || rows < l.y+l.h || pitch > 1<<20 {
		return errors.New("oscodec: decoded texture has no readable planes")
	}
	b := unsafe.Slice(m.data, pitch*(rows+(rows+1)/2))
	yAt := l.y*pitch + l.x*bytes
	cAt := rows*pitch + (l.y/2)*pitch + (l.x/2)*2*bytes
	use(b[yAt:rows*pitch], b[cAt:], pitch)
	return nil
}
