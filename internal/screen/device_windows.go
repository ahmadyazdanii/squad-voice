//go:build windows

package screen

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	d3dDriverUnknown = 0
	d3dSDKVersion    = 7

	d3d11CreateBGRASupport = 0x20
	d3d11CreateVideo       = 0x800

	dxgiFormatB8G8R8A8 = 87
	dxgiFormatNV12     = 103

	d3dUsageDefault = 0
	d3dUsageStaging = 3

	bindShaderResource = 0x8
	bindRenderTarget   = 0x20
	cpuAccessRead      = 0x20000

	mapRead = 1
)

type dxgiAdapterDesc1 struct {
	Description     [128]uint16
	VendorID        uint32
	DeviceID        uint32
	SubSysID        uint32
	Revision        uint32
	DedicatedVideo  uintptr
	DedicatedSystem uintptr
	SharedSystem    uintptr
	LUID            LUID
	Flags           uint32
}

type dxgiOutputDesc struct {
	DeviceName [32]uint16
	Desktop    rect
	Attached   int32
	Rotation   uint32
	Monitor    uintptr
}

type rect struct{ Left, Top, Right, Bottom int32 }

type texture2DDesc struct {
	Width, Height, MipLevels, ArraySize uint32
	Format                              uint32
	SampleCount, SampleQuality          uint32
	Usage, BindFlags, CPUAccess, Misc   uint32
}

type mappedSubresource struct {
	Data       unsafe.Pointer
	RowPitch   uint32
	DepthPitch uint32
}

// Device is a D3D11 device created on a specific adapter, with the video
// processor interfaces used for BGRA to NV12 conversion. It is safe for use
// from several goroutines: the device is switched to multithread-protected mode.
type Device struct {
	mu     sync.Mutex
	dev    comObj
	ctx    comObj
	vdev   comObj
	vctx   comObj
	luid   LUID
	name   string
	vendor uint32
	closed bool

	stage          comObj
	stageW, stageH int
	up             comObj
	upW, upH       int
}

// LUID returns the adapter's locally unique id (for picking the matching
// hardware encoder).
func (d *Device) LUID() LUID { return d.luid }

// AdapterName is the adapter description, for example "NVIDIA GeForce RTX 4060".
func (d *Device) AdapterName() string { return d.name }

// VendorID is the PCI vendor id of the adapter (0x10DE NVIDIA, 0x8086 Intel,
// 0x1002 AMD).
func (d *Device) VendorID() uint32 { return d.vendor }

// Pointer returns the ID3D11Device*. It stays valid until Close.
func (d *Device) Pointer() unsafe.Pointer { return d.dev.p }

// Close releases the device. Frames from it must not be used afterwards.
func (d *Device) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	d.stage.release()
	d.up.release()
	d.vctx.release()
	d.vdev.release()
	d.ctx.release()
	d.dev.release()
	d.stage, d.up, d.vctx, d.vdev, d.ctx, d.dev = comObj{}, comObj{}, comObj{}, comObj{}, comObj{}, comObj{}
}

// OpenDefaultDevice creates a device on the adapter that owns the primary
// monitor.
func OpenDefaultDevice() (*Device, error) { return OpenDeviceForMonitor(0) }

// OpenDeviceForMonitor creates a device on the adapter that drives the given
// HMONITOR (0 selects the first adapter). On hybrid-GPU laptops this is the
// adapter that composes the screen, which is the one WGC frames live on.
func OpenDeviceForMonitor(monitor uintptr) (*Device, error) {
	factory, err := createFactory()
	if err != nil {
		return nil, err
	}
	defer factory.release()

	adapter, desc, err := findAdapter(factory, monitor)
	if err != nil {
		return nil, err
	}
	defer adapter.release()

	d := &Device{luid: desc.LUID, vendor: desc.VendorID, name: windows.UTF16ToString(desc.Description[:])}
	ok := false
	defer func() {
		if !ok {
			d.Close()
		}
	}()

	levels := [2]uint32{0xB100, 0xB000} // 11_1, 11_0
	flags := uintptr(d3d11CreateBGRASupport | d3d11CreateVideo)
	var level uint32
	var dev, ctx unsafe.Pointer
	create := func(lv *uint32, n uintptr) uintptr {
		r, _, _ := procD3D11CreateDevice.Call(uintptr(adapter.p), d3dDriverUnknown, 0, flags,
			uintptr(unsafe.Pointer(lv)), n, d3dSDKVersion,
			uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&ctx)))
		return r
	}
	r := create(&levels[0], 2)
	if int32(r) < 0 {
		r = create(nil, 0)
	}
	if err := hrErr("D3D11CreateDevice", r); err != nil {
		return nil, err
	}
	d.dev, d.ctx = comObj{dev}, comObj{ctx}

	// The encoder runs on another thread and shares this device.
	if mt, err := d.dev.query(&iidID3D11Multithread); err == nil {
		mt.call(5, 1) // SetMultithreadProtected(TRUE)
		mt.release()
	}
	if d.vdev, err = d.dev.query(&iidID3D11VideoDevice); err != nil {
		return nil, fmt.Errorf("screen: adapter %q has no video processor: %w", d.name, err)
	}
	if d.vctx, err = d.ctx.query(&iidID3D11VideoContext); err != nil {
		return nil, fmt.Errorf("screen: adapter %q has no video context: %w", d.name, err)
	}
	ok = true
	return d, nil
}

func createFactory() (comObj, error) {
	var f unsafe.Pointer
	r, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&f)))
	return comObj{f}, hrErr("CreateDXGIFactory1", r)
}

// findAdapter returns the adapter driving monitor (a new reference), falling
// back to the first adapter when monitor is 0 or unknown.
func findAdapter(factory comObj, monitor uintptr) (comObj, dxgiAdapterDesc1, error) {
	var first comObj
	var firstDesc dxgiAdapterDesc1
	for i := 0; ; i++ {
		var a unsafe.Pointer
		r := factory.call(12, uintptr(i), uintptr(unsafe.Pointer(&a))) // EnumAdapters1
		if uint32(r) == dxgiErrorNotFound {
			break
		}
		if err := hrErr("EnumAdapters1", r); err != nil {
			break
		}
		ad := comObj{a}
		var desc dxgiAdapterDesc1
		if ad.call(10, uintptr(unsafe.Pointer(&desc))) != 0 { // GetDesc1
			ad.release()
			continue
		}
		if desc.Flags&2 != 0 { // DXGI_ADAPTER_FLAG_SOFTWARE
			ad.release()
			continue
		}
		if monitor != 0 && adapterOwns(ad, monitor) {
			first.release()
			return ad, desc, nil
		}
		if first.isNil() {
			first, firstDesc = ad, desc
		} else {
			ad.release()
		}
	}
	if first.isNil() {
		return comObj{}, dxgiAdapterDesc1{}, errors.New("screen: no graphics adapter found")
	}
	return first, firstDesc, nil
}

// adapterOwns reports whether one of the adapter's outputs shows monitor.
func adapterOwns(ad comObj, monitor uintptr) bool {
	for j := 0; ; j++ {
		var o unsafe.Pointer
		if r := ad.call(7, uintptr(j), uintptr(unsafe.Pointer(&o))); int32(r) < 0 { // EnumOutputs
			return false
		}
		out := comObj{o}
		var desc dxgiOutputDesc
		r := out.call(7, uintptr(unsafe.Pointer(&desc))) // GetDesc
		out.release()
		if int32(r) >= 0 && desc.Monitor == monitor {
			return true
		}
	}
}

// createTexture makes a 2D texture on the device.
func (d *Device) createTexture(w, h int, format, usage, bind, cpu uint32, init *subresourceData) (comObj, error) {
	desc := texture2DDesc{
		Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1, Format: format,
		SampleCount: 1, Usage: usage, BindFlags: bind, CPUAccess: cpu,
	}
	var tex unsafe.Pointer
	r := d.dev.call(5, uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(init)), uintptr(unsafe.Pointer(&tex)))
	return comObj{tex}, hrErr("CreateTexture2D", r)
}

type subresourceData struct {
	Mem        unsafe.Pointer
	RowPitch   uint32
	DepthPitch uint32
}

// createNV12Target makes a GPU NV12 texture usable as video processor output.
func (d *Device) createNV12Target(w, h int) (comObj, error) {
	t, err := d.createTexture(w, h, dxgiFormatNV12, d3dUsageDefault, bindRenderTarget|bindShaderResource, 0, nil)
	if err != nil {
		t, err = d.createTexture(w, h, dxgiFormatNV12, d3dUsageDefault, bindRenderTarget, 0, nil)
	}
	return t, err
}

// UploadNV12 copies a packed NV12 picture into a GPU texture and returns it as
// a Frame. The texture is reused by the next call with the same size, so the
// frame is only valid until then. Used by tests and benchmarks.
func (d *Device) UploadNV12(nv12 []byte, w, h int) (*Frame, error) {
	if w <= 0 || h <= 0 || w%2 != 0 || h%2 != 0 || len(nv12) < NV12Size(w, h) {
		return nil, errors.New("screen: bad NV12 upload size")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, ErrClosed
	}
	if d.up.isNil() || d.upW != w || d.upH != h {
		d.up.release()
		d.up = comObj{}
		t, err := d.createNV12Target(w, h)
		if err != nil {
			return nil, err
		}
		d.up, d.upW, d.upH = t, w, h
	}
	// UpdateSubresource(dst, 0, nil box, data, rowPitch, 0)
	d.ctx.call(48, uintptr(d.up.p), 0, 0, uintptr(unsafe.Pointer(&nv12[0])), uintptr(w), 0)
	d.ctx.call(111) // Flush
	return &Frame{Texture: d.up.p, Width: w, Height: h, dev: d}, nil
}

// ReadNV12 copies the GPU picture into dst (packed NV12, reallocated when too
// small) and returns it. This is the path to the software encoder.
func (f *Frame) ReadNV12(dst []byte) ([]byte, error) {
	d := f.dev
	if d == nil || f.Texture == nil {
		return nil, errors.New("screen: frame has no GPU texture")
	}
	w, h := f.Width, f.Height
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, ErrClosed
	}
	if d.stage.isNil() || d.stageW != w || d.stageH != h {
		d.stage.release()
		d.stage = comObj{}
		t, err := d.createTexture(w, h, dxgiFormatNV12, d3dUsageStaging, 0, cpuAccessRead, nil)
		if err != nil {
			return nil, err
		}
		d.stage, d.stageW, d.stageH = t, w, h
	}
	d.ctx.call(47, uintptr(d.stage.p), uintptr(f.Texture)) // CopyResource
	var m mappedSubresource
	if err := hrErr("Map", d.ctx.call(14, uintptr(d.stage.p), 0, mapRead, 0, uintptr(unsafe.Pointer(&m)))); err != nil {
		return nil, err
	}
	defer d.ctx.call(15, uintptr(d.stage.p), 0) // Unmap

	size := NV12Size(w, h)
	if cap(dst) < size {
		dst = make([]byte, size)
	}
	dst = dst[:size]
	pitch := int(m.RowPitch)
	src := unsafe.Slice((*byte)(m.Data), pitch*h*3/2)
	for y := 0; y < h; y++ {
		copy(dst[y*w:(y+1)*w], src[y*pitch:y*pitch+w])
	}
	uvSrc := src[pitch*h:]
	uvDst := dst[w*h:]
	for y := 0; y < h/2; y++ {
		copy(uvDst[y*w:(y+1)*w], uvSrc[y*pitch:y*pitch+w])
	}
	return dst, nil
}

// deviceRemoved returns a non-nil error when the GPU reset or was unplugged.
func (d *Device) deviceRemoved() error {
	r := d.dev.call(39)
	return hrErr("device removed", r)
}
