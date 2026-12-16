//go:build windows

package vcodec

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// MaxAccessUnit bounds the size of one access unit given to Decode.
const MaxAccessUnit = 4 << 20

const maxConsecutiveErrors = 8

// errRebuildDelayed is returned while the decoder is down and the rebuild limit
// holds the next attempt back.
var errRebuildDelayed = errors.New("vcodec: decoder is being rebuilt, try again shortly")

// DecoderStats are counters of a decoder.
type DecoderStats struct {
	Frames   uint64 // pictures delivered
	Errors   uint64 // access units the decoder failed on
	Rejected uint64 // access units refused by the size bound or format check
	Resets   uint64 // times the decoder was rebuilt
}

// Decoder decodes Annex-B H.264 access units to NV12 pictures with the
// Microsoft H.264 decoder. It is meant for streams from other participants, so
// it refuses anything announcing a picture larger than 1920x1088 or smaller
// than 16x16 and recovers from garbage by rebuilding itself.
//
// Like Encoder, it owns a private locked OS thread; calls may come from any
// goroutine and are serialized.
type Decoder struct {
	w *worker

	mu     sync.Mutex
	closed bool
	d      *mfDecoder
	stats  DecoderStats
}

// NewDecoder opens a decoder.
func NewDecoder() (*Decoder, error) {
	if err := startMF(); err != nil {
		return nil, err
	}
	dec := &Decoder{w: newWorker()}
	var err error
	dec.w.do(func() { dec.d, err = openDecoder() })
	if err != nil {
		dec.w.stop()
		stopMF()
		return nil, err
	}
	return dec, nil
}

// Stats returns the counters.
func (d *Decoder) Stats() DecoderStats {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stats
}

// Decode feeds one complete access unit and calls fn for every picture it
// yields (usually one; none until the first keyframe). The Frame passed to fn
// is only valid during the call. Errors do not poison the decoder: after a
// failure the next keyframe resynchronizes it.
func (d *Decoder) Decode(au []byte, fn func(*Frame)) error {
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return ErrClosed
	}
	var err error
	var frames, resets uint64
	ok := d.w.do(func() {
		err = d.d.decode(au, fn)
		frames, resets = d.d.frames, d.d.resets
	})
	if !ok {
		return ErrClosed
	}
	d.mu.Lock()
	switch {
	case errors.Is(err, ErrBadStream):
		d.stats.Rejected++
	case err != nil:
		d.stats.Errors++
	}
	d.stats.Frames, d.stats.Resets = frames, resets
	d.mu.Unlock()
	return err
}

// Reset drops all decoder state; decoding resumes at the next keyframe.
func (d *Decoder) Reset() error {
	var err error
	var resets uint64
	if !d.w.do(func() { _, err = d.d.rebuild(); resets = d.d.resets }) {
		return ErrClosed
	}
	d.mu.Lock()
	d.stats.Resets = resets
	d.mu.Unlock()
	return err
}

// Close releases the decoder.
func (d *Decoder) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	d.mu.Unlock()
	d.w.do(d.d.close)
	d.w.stop()
	stopMF()
}

// mfDecoder is the thread-affine decoder state.
type mfDecoder struct {
	mft      comObj
	provides bool

	outSample, outBuf comObj

	// current output layout
	codedW, codedH int
	stride         int
	dispX, dispY   int
	dispW, dispH   int
	haveType       bool

	frames   uint64
	resets   uint64
	errs     int
	nextTime int64
	limit    rebuildLimiter // survives a rebuild
}

func openDecoder() (*mfDecoder, error) {
	d := &mfDecoder{}
	if err := d.open(); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

func (d *mfDecoder) open() error {
	var p unsafe.Pointer
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMSH264Decoder)), 0, clsctxInproc,
		uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&p)))
	if err := hrErr("CoCreateInstance(H264 decoder)", r); err != nil {
		return err
	}
	d.mft = comObj{p}
	var ap unsafe.Pointer
	if d.mft.call(8, uintptr(unsafe.Pointer(&ap))) == 0 {
		attrs := comObj{ap}
		attrs.setU32(&keyLowLatency, 1)
		attrs.release()
	}
	if c, err := d.mft.query(&iidICodecAPI); err == nil {
		c.capiSetBool(&capiLowLatency, true)
		c.release()
	}
	in, err := newVideoType(&guidSubtypeH264, 0, 0, 30)
	if err != nil {
		return err
	}
	r = d.mft.call(15, 0, uintptr(in.p), 0)
	in.release()
	if err := hrErr("SetInputType", r); err != nil {
		return err
	}
	if err := d.chooseOutput(); err != nil {
		return err
	}
	d.mft.call(23, mftMsgBeginStreaming, 0)
	d.mft.call(23, mftMsgStartOfStream, 0)
	return nil
}

// chooseOutput selects NV12 output and reads its layout.
func (d *mfDecoder) chooseOutput() error {
	d.haveType = false
	for i := 0; i < 32; i++ {
		var tp unsafe.Pointer
		if r := d.mft.call(14, 0, uintptr(i), uintptr(unsafe.Pointer(&tp))); int32(r) < 0 {
			break
		}
		t := comObj{tp}
		var sub windows.GUID
		if t.call(10, uintptr(unsafe.Pointer(&keyMTSubtype)), uintptr(unsafe.Pointer(&sub))) == 0 && sub == guidSubtypeNV12 {
			r := d.mft.call(16, 0, uintptr(t.p), 0)
			t.release()
			if int32(r) >= 0 {
				return d.readLayout()
			}
			continue
		}
		t.release()
	}
	return errors.New("vcodec: decoder offers no NV12 output")
}

// readLayout reads size, stride and crop of the current output type and
// prepares the output sample. It enforces the size bounds.
func (d *mfDecoder) readLayout() error {
	var tp unsafe.Pointer
	if err := hrErr("GetOutputCurrentType", d.mft.call(18, 0, uintptr(unsafe.Pointer(&tp)))); err != nil {
		return err
	}
	t := comObj{tp}
	defer t.release()
	sz, err := t.getU64(&keyMTFrameSize)
	if err != nil {
		return err
	}
	w, h := int(sz>>32), int(uint32(sz))
	if !validSize(w, h) {
		return ErrBadStream
	}
	d.codedW, d.codedH = w, h
	d.stride = w
	if s, err := t.getU32(&keyMTStride); err == nil && int32(s) > 0 && int(s) >= w && int(s) <= 1<<14 {
		d.stride = int(s)
	}
	d.dispX, d.dispY, d.dispW, d.dispH = 0, 0, w, h
	if blob, err := t.getBlob(&keyMTMinAperture); err == nil && len(blob) >= 16 {
		// MFVideoArea: MFOffset{fract u16, value i16} x2, SIZE{cx, cy int32}
		ox := int(int16(binary.LittleEndian.Uint16(blob[2:])))
		oy := int(int16(binary.LittleEndian.Uint16(blob[6:])))
		cx := int(int32(binary.LittleEndian.Uint32(blob[8:])))
		cy := int(int32(binary.LittleEndian.Uint32(blob[12:])))
		if ox >= 0 && oy >= 0 && cx >= MinDim && cy >= MinDim && ox+cx <= w && oy+cy <= h {
			d.dispX, d.dispY, d.dispW, d.dispH = ox&^1, oy&^1, cx, cy
		}
	}
	d.haveType = true

	var si streamInfo
	if err := hrErr("GetOutputStreamInfo", d.mft.call(7, 0, uintptr(unsafe.Pointer(&si)))); err != nil {
		return err
	}
	d.provides = si.Flags&(outputProvidesSamples|0x200) != 0
	d.outSample.release()
	d.outBuf.release()
	d.outSample, d.outBuf = comObj{}, comObj{}
	if !d.provides {
		need := d.stride * d.codedH * 3 / 2
		if int(si.Size) > need {
			need = int(si.Size)
		}
		if d.outSample, d.outBuf, err = newSample(need); err != nil {
			return err
		}
	}
	return nil
}

func (d *mfDecoder) decode(au []byte, fn func(*Frame)) error {
	if d.mft.isNil() { // a previous rebuild failed
		did, err := d.rebuild()
		if err != nil {
			return err
		}
		if !did {
			return errRebuildDelayed
		}
	}
	if len(au) == 0 || len(au) > MaxAccessUnit || !isAnnexB(au) {
		return ErrBadStream
	}
	if CheckStream(au) != nil {
		return ErrBadStream // refused before it reaches the decoder
	}
	sample, buf, err := newSample(len(au))
	if err != nil {
		return err
	}
	defer sample.release()
	defer buf.release()
	ptr, _, _, err := buf.lock()
	if err != nil {
		return err
	}
	copy(unsafe.Slice((*byte)(ptr), len(au)), au)
	buf.unlock()
	buf.setLen(len(au))
	sample.setTimes(d.nextTime, 333333)
	d.nextTime += 333333

	err = d.feed(sample, fn)
	switch {
	case errors.Is(err, ErrBadStream):
		_, _ = d.rebuild()
		return err
	case err != nil:
		d.errs++
		if d.errs >= maxConsecutiveErrors {
			_, _ = d.rebuild()
		}
		return err
	}
	d.errs = 0
	return nil
}

func (d *mfDecoder) feed(sample comObj, fn func(*Frame)) error {
	for attempt := 0; attempt < 3; attempt++ {
		r := d.mft.call(24, 0, uintptr(sample.p), 0) // ProcessInput
		switch uint32(r) {
		case hrNotAccepting:
			if err := d.drain(fn); err != nil {
				return err
			}
			continue
		case hrTypeNotSet:
			if err := d.chooseOutput(); err != nil {
				return err
			}
			continue
		}
		if err := hrErr("ProcessInput", r); err != nil {
			return err
		}
		return d.drain(fn)
	}
	return errors.New("vcodec: decoder did not accept input")
}

// drain collects all pictures that are ready.
func (d *mfDecoder) drain(fn func(*Frame)) error {
	for guard := 0; guard < 64; guard++ {
		if !d.haveType {
			if err := d.chooseOutput(); err != nil {
				return err
			}
		}
		out, hr := processOutput(d.mft, d.outSample)
		switch {
		case hr == hrNeedMoreInput:
			return nil
		case hr == hrStreamChange:
			if err := d.chooseOutput(); err != nil {
				return err
			}
			continue
		case int32(hr) < 0:
			return &HRESULTError{Op: "ProcessOutput", HR: hr}
		}
		if out.isNil() {
			return nil
		}
		err := d.deliver(out, fn)
		if d.provides {
			out.release()
		} else {
			d.outBuf.setLen(0) // the MFT expects an empty buffer next time
		}
		if err != nil {
			return err
		}
	}
	return errors.New("vcodec: decoder produced too many pictures for one access unit")
}

// deliver exposes the decoded NV12 picture to fn, cropped to the display area.
func (d *mfDecoder) deliver(s comObj, fn func(*Frame)) error {
	buf, err := s.contiguous()
	if err != nil {
		return err
	}
	defer buf.release()
	ptr, _, n, err := buf.lock()
	if err != nil {
		return err
	}
	defer buf.unlock()
	ySize := d.stride * d.codedH
	if int(n) < ySize*3/2 {
		return errors.New("vcodec: short decoder output")
	}
	mem := unsafe.Slice((*byte)(ptr), int(n))
	f := &Frame{
		Width: d.dispW, Height: d.dispH,
		YStride: d.stride, UVStride: d.stride,
		Y:  mem[d.dispY*d.stride+d.dispX : ySize],
		UV: mem[ySize+(d.dispY/2)*d.stride+d.dispX : ySize*3/2],
	}
	d.frames++
	d.limit.picture()
	if fn != nil {
		fn(f)
	}
	return nil
}

// rebuild is recreate, but after several rebuilds in a row that gave no picture
// it happens at most once per second: a stream that only fails must not make us
// build a decoder per access unit. It reports whether it rebuilt.
func (d *mfDecoder) rebuild() (bool, error) {
	if !d.limit.allow(time.Now()) {
		return false, nil
	}
	return true, d.recreate()
}

// recreate throws the decoder away and opens a fresh one.
func (d *mfDecoder) recreate() error {
	resets, frames, next, limit := d.resets+1, d.frames, d.nextTime, d.limit
	d.close()
	*d = mfDecoder{resets: resets, frames: frames, nextTime: next, limit: limit}
	if err := d.open(); err != nil {
		d.close()
		resets, frames, next, limit = d.resets, d.frames, d.nextTime, d.limit
		*d = mfDecoder{resets: resets, frames: frames, nextTime: next, limit: limit}
		return err
	}
	return nil
}

func (d *mfDecoder) close() {
	if !d.mft.isNil() {
		d.mft.call(23, mftMsgFlush, 0)
		d.mft.call(23, mftMsgEndStreaming, 0)
	}
	d.outSample.release()
	d.outBuf.release()
	d.mft.release()
	d.outSample, d.outBuf, d.mft = comObj{}, comObj{}, comObj{}
	d.haveType = false
}
