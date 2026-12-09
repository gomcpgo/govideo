//go:build windows && (amd64 || arm64)

package oscodec

// Decoding on the graphics processor. The decoders of Windows are the same
// transforms either way: one that says it knows Direct3D 11 (MF_SA_D3D11_AWARE)
// and is handed a device manager decodes with the video decoder of that
// device (DXVA), and gives its pictures as textures in samples of its own.
//
// The decoder has a fixed number of those textures, and waits without end
// for one to come back when all are out, so a picture never keeps one: it is
// copied, on the graphics processor, into a staging texture of the decoder's
// own, and the decoder's is given back at once. The copy is only queued, and
// so is the decoding before it: the processor waits for both when it reads
// the staging texture, which is when the picture is shown and not before.
//
// The constants and the order of each interface's methods are those of the
// Windows SDK headers (d3d11.h, d3d10.h, dxgi.h, mfobjects.h, mftransform.h).

import (
	"errors"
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
)

const (
	msgSetD3DManager = 2 // MFT_MESSAGE_SET_D3D_MANAGER

	slotEnumAdapters            = 7  // IDXGIFactory
	slotSetMultithreadProtected = 5  // ID3D10Multithread
	slotResetDevice             = 7  // IMFDXGIDeviceManager
	slotGetResource             = 3  // IMFDXGIBuffer
	slotGetSubresourceIndex     = 4  // IMFDXGIBuffer
	slotCreateTexture2D         = 5  // ID3D11Device
	slotGetDesc                 = 10 // ID3D11Texture2D
	slotMap                     = 14 // ID3D11DeviceContext
	slotUnmap                   = 15 // ID3D11DeviceContext
	slotCopySubresourceRegion   = 46 // ID3D11DeviceContext

	formatNV12 = 103 // DXGI_FORMAT_NV12
	formatP010 = 104 // DXGI_FORMAT_P010
)

// graphics is the Direct3D 11 device the decoders share, made once and kept
// for the life of the process; manager is nil on a machine without one.
var graphics struct {
	once                     sync.Once
	manager, device, context *comObject // IMFDXGIDeviceManager, ID3D11Device, ID3D11DeviceContext
}

// graphicsDevice makes the device, if it can be made. It is the default
// adapter's unless GOVIDEO_MF_ADAPTER numbers another (an experiment's
// switch: see useGraphics).
func graphicsDevice() bool {
	graphics.once.Do(func() {
		var create, createManager, createFactory proc
		if systemProcs("d3d11.dll", []string{"D3D11CreateDevice"}, []*proc{&create}) != nil ||
			systemProcs("mfplat.dll", []string{"MFCreateDXGIDeviceManager"}, []*proc{&createManager}) != nil {
			return
		}
		const (
			driverUnknown  = 0     // D3D_DRIVER_TYPE_UNKNOWN: the adapter given
			driverHardware = 1     // D3D_DRIVER_TYPE_HARDWARE
			videoSupport   = 0x800 // D3D11_CREATE_DEVICE_VIDEO_SUPPORT
			sdkVersion     = 7     // D3D11_SDK_VERSION
		)
		var adapter *comObject
		driver := uintptr(driverHardware)
		if n, err := strconv.Atoi(os.Getenv("GOVIDEO_MF_ADAPTER")); err == nil && n >= 0 {
			var factory *comObject
			if systemProcs("dxgi.dll", []string{"CreateDXGIFactory1"}, []*proc{&createFactory}) != nil ||
				failed(createFactory.call(uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))) {
				return
			}
			hr := factory.call(slotEnumAdapters, uintptr(n), uintptr(unsafe.Pointer(&adapter)))
			factory.release()
			if failed(hr) {
				return
			}
			defer adapter.release()
			driver = driverUnknown
		}
		var dev, ctx *comObject
		var level uint32
		if hr := create.call(uintptr(unsafe.Pointer(adapter)), driver, 0, videoSupport, 0, 0, sdkVersion,
			uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&ctx))); failed(hr) {
			return
		}
		// The decoder uses the device from threads of its own.
		var mt *comObject
		if hr := dev.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidMultithread)), uintptr(unsafe.Pointer(&mt))); failed(hr) {
			dev.release()
			ctx.release()
			return
		}
		mt.call(slotSetMultithreadProtected, 1)
		mt.release()
		var token uint32
		var mgr *comObject
		if hr := createManager.call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&mgr))); failed(hr) {
			dev.release()
			ctx.release()
			return
		}
		if hr := mgr.call(slotResetDevice, uintptr(unsafe.Pointer(dev)), uintptr(token)); failed(hr) {
			mgr.release()
			dev.release()
			ctx.release()
			return
		}
		graphics.manager, graphics.device, graphics.context = mgr, dev, ctx
	})
	return graphics.manager != nil
}

// useGraphics hands a transform the device manager, and reports whether the
// transform took it: whether it will decode on the graphics processor.
//
// It is an experiment, on only where GOVIDEO_MF_GPU is set.
func (t *transform) useGraphics() bool {
	if os.Getenv("GOVIDEO_MF_GPU") == "" {
		return false
	}
	var own *comObject
	if hr := t.mft.call(slotGetAttributes, uintptr(unsafe.Pointer(&own))); failed(hr) || own == nil {
		return false
	}
	aware, _ := get32(own, &d3d11Aware)
	own.release()
	if aware == 0 || !graphicsDevice() {
		return false
	}
	return !failed(t.mft.call(slotProcessMessage, msgSetD3DManager, uintptr(unsafe.Pointer(graphics.manager))))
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
	desc textureDesc
}

// stage queues a copy of the texture of a sample the decoder gave into a
// staging texture, and returns that. ok is false, with no error, for a
// sample that holds no texture: its picture is in memory.
func (d *mfVideoDecoder) stage(s *comObject) (st texture, ok bool, err error) {
	var buf, dxgi, tex *comObject
	if hr := s.call(slotConvertToContiguos, uintptr(unsafe.Pointer(&buf))); failed(hr) {
		return texture{}, false, mfErr("reading a sample", hr)
	}
	defer buf.release()
	if hr := buf.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidDXGIBuffer)), uintptr(unsafe.Pointer(&dxgi))); failed(hr) {
		return texture{}, false, nil
	}
	defer dxgi.release()
	if hr := dxgi.call(slotGetResource, uintptr(unsafe.Pointer(&iidTexture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) {
		return texture{}, false, mfErr("reading a texture", hr)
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
		return texture{}, false, errors.New("oscodec: the decoder gave a texture of no size")
	}
	st.desc = textureDesc{width: from.width, height: from.height, mips: 1, array: 1, format: from.format,
		sampleCount: 1, usage: usageStaging, cpuAccess: cpuRead}
	d.mu.Lock()
	for n := len(d.stages); n > 0 && st.t == nil; n = len(d.stages) {
		last := d.stages[n-1]
		d.stages = d.stages[:n-1]
		if last.desc == st.desc {
			st.t = last.t
		} else {
			last.t.release() // of a picture size the stream has left
		}
	}
	d.mu.Unlock()
	if st.t == nil {
		if hr := graphics.device.call(slotCreateTexture2D, uintptr(unsafe.Pointer(&st.desc)), 0, uintptr(unsafe.Pointer(&st.t))); failed(hr) {
			return texture{}, false, mfErr("making a texture to read pictures from", hr)
		}
	}
	graphics.context.call(slotCopySubresourceRegion, uintptr(unsafe.Pointer(st.t)), 0, 0, 0, 0,
		uintptr(unsafe.Pointer(tex)), uintptr(index), 0)
	return st, true, nil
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
	ctx := graphics.context
	if hr := ctx.call(slotMap, uintptr(unsafe.Pointer(x.t)), 0, mapRead, 0, uintptr(unsafe.Pointer(&m))); failed(hr) {
		return mfErr("reading a decoded texture", hr)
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
