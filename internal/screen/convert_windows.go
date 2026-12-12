//go:build windows

package screen

import (
	"fmt"
	"unsafe"
)

// converter turns BGRA desktop frames into scaled NV12 textures with the D3D11
// video processor: colour conversion (BT.709, limited range) and scaling both
// run on the GPU, so nothing touches the CPU on the way to a hardware encoder.
type converter struct {
	dev  *Device
	enum comObj
	vp   comObj

	outW, outH int
	srcRect    rect
	ring       []nv12Target
	next       int
}

// nv12Target is one output texture and its video processor output view.
type nv12Target struct {
	tex  comObj
	view comObj
}

type vpContentDesc struct {
	InputFrameFormat          uint32
	InNum, InDen              uint32
	InputWidth, InputHeight   uint32
	OutNum, OutDen            uint32
	OutputWidth, OutputHeight uint32
	Usage                     uint32
}

type vpInputViewDesc struct {
	FourCC        uint32
	ViewDimension uint32 // D3D11_VPIV_DIMENSION_TEXTURE2D = 1
	MipSlice      uint32
	ArraySlice    uint32
}

type vpOutputViewDesc struct {
	ViewDimension uint32 // D3D11_VPOV_DIMENSION_TEXTURE2D = 1
	Union         [3]uint32
}

// vpStream is D3D11_VIDEO_PROCESSOR_STREAM.
type vpStream struct {
	Enable         int32
	OutputIndex    uint32
	InputFrame     uint32
	PastFrames     uint32
	FutureFrames   uint32
	PastSurfaces   unsafe.Pointer
	InputSurface   unsafe.Pointer
	FutureSurfaces unsafe.Pointer
	PastRight      unsafe.Pointer
	InputRight     unsafe.Pointer
	FutureRight    unsafe.Pointer
}

const (
	vpColorInput  = 0x00 // full range RGB
	vpColorOutput = 0x14 // BT.709, 16-235
)

// newConverter prepares a video processor for sources of srcW x srcH producing
// outW x outH pictures, with ringSize output textures.
func newConverter(dev *Device, srcW, srcH, outW, outH, ringSize int) (*converter, error) {
	c := &converter{dev: dev, outW: outW, outH: outH}
	ok := false
	defer func() {
		if !ok {
			c.close()
		}
	}()

	desc := vpContentDesc{
		InNum: 30, InDen: 1, InputWidth: uint32(srcW), InputHeight: uint32(srcH),
		OutNum: 30, OutDen: 1, OutputWidth: uint32(outW), OutputHeight: uint32(outH), Usage: 1, // optimal speed
	}
	var p unsafe.Pointer
	r := dev.vdev.call(10, uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&p)))
	if err := hrErr("CreateVideoProcessorEnumerator", r); err != nil {
		return nil, err
	}
	c.enum = comObj{p}
	p = nil
	r = dev.vdev.call(4, uintptr(c.enum.p), 0, uintptr(unsafe.Pointer(&p)))
	if err := hrErr("CreateVideoProcessor", r); err != nil {
		return nil, err
	}
	c.vp = comObj{p}

	vc := dev.vctx
	dst := rect{0, 0, int32(outW), int32(outH)}
	vc.call(13, uintptr(c.vp.p), 1, uintptr(unsafe.Pointer(&dst)))    // SetOutputTargetRect
	vc.call(31, uintptr(c.vp.p), 0, 1, uintptr(unsafe.Pointer(&dst))) // SetStreamDestRect
	cs := uint32(vpColorOutput)
	vc.call(15, uintptr(c.vp.p), uintptr(unsafe.Pointer(&cs))) // SetOutputColorSpace
	cs = vpColorInput
	vc.call(28, uintptr(c.vp.p), 0, uintptr(unsafe.Pointer(&cs))) // SetStreamColorSpace
	vc.call(27, uintptr(c.vp.p), 0, 0)                            // SetStreamFrameFormat(progressive)
	vc.call(37, uintptr(c.vp.p), 0, 0)                            // SetStreamAutoProcessingMode(off)
	c.setSource(srcW, srcH)

	for i := 0; i < ringSize; i++ {
		t, err := dev.createNV12Target(outW, outH)
		if err != nil {
			return nil, fmt.Errorf("screen: output texture %dx%d: %w", outW, outH, err)
		}
		tg := nv12Target{tex: t}
		c.ring = append(c.ring, tg)
		ovd := vpOutputViewDesc{ViewDimension: 1}
		var v unsafe.Pointer
		r := dev.vdev.call(9, uintptr(t.p), uintptr(c.enum.p), uintptr(unsafe.Pointer(&ovd)), uintptr(unsafe.Pointer(&v)))
		if err := hrErr("CreateVideoProcessorOutputView", r); err != nil {
			return nil, err
		}
		c.ring[i].view = comObj{v}
	}
	ok = true
	return c, nil
}

func (c *converter) close() {
	for _, t := range c.ring {
		t.view.release()
		t.tex.release()
	}
	c.ring = nil
	c.vp.release()
	c.enum.release()
	c.vp, c.enum = comObj{}, comObj{}
}

// setSource selects the part of the input texture that holds the picture.
func (c *converter) setSource(w, h int) {
	c.srcRect = rect{0, 0, int32(w), int32(h)}
	c.dev.vctx.call(30, uintptr(c.vp.p), 0, 1, uintptr(unsafe.Pointer(&c.srcRect))) // SetStreamSourceRect
}

// convert scales and converts the BGRA texture src (whose picture occupies the
// top-left srcW x srcH) into the next ring texture and returns it.
func (c *converter) convert(src unsafe.Pointer, srcW, srcH int) (nv12Target, error) {
	if int32(srcW) != c.srcRect.Right || int32(srcH) != c.srcRect.Bottom {
		c.setSource(srcW, srcH)
	}
	tg := c.ring[c.next]
	c.next = (c.next + 1) % len(c.ring)

	ivd := vpInputViewDesc{ViewDimension: 1}
	var iv unsafe.Pointer
	r := c.dev.vdev.call(8, uintptr(src), uintptr(c.enum.p), uintptr(unsafe.Pointer(&ivd)), uintptr(unsafe.Pointer(&iv)))
	if err := hrErr("CreateVideoProcessorInputView", r); err != nil {
		return tg, err
	}
	view := comObj{iv}
	defer view.release()

	st := vpStream{Enable: 1, InputSurface: iv}
	r = c.dev.vctx.call(53, uintptr(c.vp.p), uintptr(tg.view.p), 0, 1, uintptr(unsafe.Pointer(&st))) // VideoProcessorBlt
	if err := hrErr("VideoProcessorBlt", r); err != nil {
		return tg, err
	}
	c.dev.ctx.call(111) // Flush: hand the work to the GPU now
	return tg, nil
}
