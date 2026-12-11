//go:build windows

package vcodec

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	needInputWait  = 30 * time.Millisecond  // how long a picture waits for the encoder to accept it
	outputWait     = 60 * time.Millisecond  // how long to wait for the output of a picture
	pollInterval   = 300 * time.Microsecond // event polling step for asynchronous encoders
	maxTimeouts    = 3                      // output timeouts before we stop waiting for output
	minOutputBytes = 1 << 20
)

// mfEncoder is the thread-affine part of an Encoder: every method must run on
// the encoder's worker thread.
type mfEncoder struct {
	cfg  EncoderConfig
	info EncoderInfo

	mft      comObj // IMFTransform
	codec    comObj // ICodecAPI
	events   comObj // IMFMediaEventGenerator (asynchronous MFTs)
	activate comObj // IMFActivate of a hardware MFT
	manager  comObj // IMFDXGIDeviceManager
	async    bool
	gpu      bool // takes D3D textures
	provides bool // the MFT allocates output samples

	outSample, outBuf comObj // reusable output sample for MFTs that need one
	outCap            int

	needInput int
	inFlight  int
	timeouts  int
	pending   []Packet

	forceKey bool
	lastKey  time.Time
	params   []byte // SPS+PPS, Annex-B
	started  time.Time
	frameDur int64 // 100 ns units
	bitrate  int
	dropped  uint64
}

// openEncoder tries the hardware encoders for the device's adapter, then the
// software encoder.
func openEncoder(cfg EncoderConfig) (*mfEncoder, error) {
	var firstErr error
	if cfg.Device != nil && !cfg.ForceSoftware {
		m, err := openHardware(cfg)
		if err == nil {
			return m, nil
		}
		firstErr = err
	}
	m, err := openSoftware(cfg)
	if err != nil {
		if firstErr != nil {
			return nil, fmt.Errorf("%w (hardware encoder: %v)", err, firstErr)
		}
		return nil, err
	}
	return m, nil
}

func newMF(cfg EncoderConfig) *mfEncoder {
	return &mfEncoder{cfg: cfg, bitrate: cfg.Bitrate, frameDur: int64(10_000_000 / cfg.FPS)}
}

// mftTypeInfo is MFT_REGISTER_TYPE_INFO.
type mftTypeInfo struct{ Major, Subtype windows.GUID }

func openHardware(cfg EncoderConfig) (*mfEncoder, error) {
	if err := procMFTEnum2.Find(); err != nil {
		return nil, errors.New("MFTEnum2 is not available")
	}
	attrs, err := createAttributes(1)
	if err != nil {
		return nil, err
	}
	defer attrs.release()
	luid := cfg.Device.LUID().Uint64()
	if err := attrs.setBlob(&keyAdapterLUID, (*[8]byte)(unsafe.Pointer(&luid))[:]); err != nil {
		return nil, err
	}
	in := mftTypeInfo{guidMajorVideo, guidSubtypeNV12}
	out := mftTypeInfo{guidMajorVideo, guidSubtypeH264}
	var arr unsafe.Pointer
	var n uint32
	r, _, _ := procMFTEnum2.Call(uintptr(unsafe.Pointer(&guidCategoryVideoEncoder)), mftEnumHardware|mftEnumSortAndFilter,
		uintptr(unsafe.Pointer(&in)), uintptr(unsafe.Pointer(&out)), uintptr(attrs.p), uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
	if err := hrErr("MFTEnum2", r); err != nil {
		return nil, err
	}
	if arr == nil || n == 0 {
		return nil, fmt.Errorf("no hardware H.264 encoder on adapter %q", cfg.Device.AdapterName())
	}
	acts := unsafe.Slice((*comObj)(arr), int(n))
	defer func() {
		for _, a := range acts {
			a.release()
		}
		windows.CoTaskMemFree(arr)
	}()

	var lastErr error
	for _, a := range acts {
		m := newMF(cfg)
		m.info = EncoderInfo{Name: a.getString(&keyFriendlyName), Hardware: true, Adapter: cfg.Device.AdapterName()}
		var mp unsafe.Pointer
		if err := hrErr("ActivateObject", a.call(33, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&mp)))); err != nil {
			lastErr = err
			continue
		}
		m.mft = comObj{mp}
		m.activate = a
		a.call(0 + 1) // AddRef: the deferred release above drops the enumeration's reference
		if err := m.initHardware(); err != nil {
			lastErr = fmt.Errorf("%s: %w", m.info.Name, err)
			m.close()
			continue
		}
		return m, nil
	}
	return nil, lastErr
}

func (m *mfEncoder) initHardware() error {
	attrs, err := m.attributes()
	if err != nil {
		return err
	}
	defer attrs.release()
	if v, err := attrs.getU32(&keyTransformAsync); err == nil && v != 0 {
		m.async = true
		if err := attrs.setU32(&keyAsyncUnlock, 1); err != nil {
			return err
		}
	}
	attrs.setU32(&keyLowLatency, 1)

	// Share the capture device with the encoder so textures need no copy.
	var token uint32
	var p unsafe.Pointer
	r, _, _ := procMFCreateDXGIMgr.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&p)))
	if err := hrErr("MFCreateDXGIDeviceManager", r); err == nil {
		m.manager = comObj{p}
		if err := hrErr("ResetDevice", m.manager.call(7, uintptr(m.cfg.Device.Pointer()), uintptr(token))); err == nil {
			if err := hrErr("SET_D3D_MANAGER", m.mft.call(23, mftMsgSetD3DManager, uintptr(m.manager.p))); err == nil {
				m.gpu = true
			}
		}
		if !m.gpu {
			m.manager.release()
			m.manager = comObj{}
		}
	}
	m.info.GPUInput = m.gpu
	if err := m.configure(); err != nil {
		return err
	}
	if m.async {
		ev, err := m.mft.query(&iidIMFMediaEventGen)
		if err != nil {
			return err
		}
		m.events = ev
	}
	return m.begin()
}

func openSoftware(cfg EncoderConfig) (*mfEncoder, error) {
	m := newMF(cfg)
	var p unsafe.Pointer
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMSH264Encoder)), 0, clsctxInproc,
		uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&p)))
	if err := hrErr("CoCreateInstance(H264 encoder)", r); err != nil {
		return nil, fmt.Errorf("software H.264 encoder unavailable: %w", err)
	}
	m.mft = comObj{p}
	m.info = EncoderInfo{Name: "Microsoft H.264 Encoder (software)"}
	if attrs, err := m.attributes(); err == nil {
		if v, err := attrs.getU32(&keyTransformAsync); err == nil && v != 0 {
			m.async = true
			attrs.setU32(&keyAsyncUnlock, 1)
			if ev, err := m.mft.query(&iidIMFMediaEventGen); err == nil {
				m.events = ev
			}
		}
		attrs.setU32(&keyLowLatency, 1)
		attrs.release()
	}
	if err := m.configure(); err != nil {
		m.close()
		return nil, err
	}
	if err := m.begin(); err != nil {
		m.close()
		return nil, err
	}
	return m, nil
}

func (m *mfEncoder) attributes() (comObj, error) {
	var p unsafe.Pointer
	r := m.mft.call(8, uintptr(unsafe.Pointer(&p)))
	return comObj{p}, hrErr("GetAttributes", r)
}

// configure applies the low-latency codec settings and sets the media types.
func (m *mfEncoder) configure() error {
	if c, err := m.mft.query(&iidICodecAPI); err == nil {
		m.codec = c
		// Best effort: not every encoder supports every property.
		// Software: constant bitrate. Hardware: peak-constrained VBR, because
		// hardware encoders (Intel Quick Sync at least) ignore runtime bitrate
		// changes in CBR mode but follow them in VBR.
		if m.info.Hardware {
			c.capiSetU32(&capiRateControl, 1) // eAVEncCommonRateControlMode_PeakConstrainedVBR
			c.capiSetU32(&capiMaxBitrate, uint32(m.bitrate))
		} else {
			c.capiSetU32(&capiRateControl, 0) // eAVEncCommonRateControlMode_CBR
		}
		c.capiSetU32(&capiMeanBitrate, uint32(m.bitrate))
		c.capiSetBool(&capiLowLatency, true)
		c.capiSetBool(&capiCommonLow, true)
		c.capiSetBool(&capiRealTime, true)
		c.capiSetU32(&capiBPictures, 0)
		c.capiSetU32(&capiBufferSize, uint32(m.bitrate/2)) // 0.5 s of video
		c.capiSetU32(&capiGOPSize, 0x7FFFFFFF)             // keyframes only on request
	}

	var outErr error
	set := false
	for _, profile := range []uint32{77, 66, 0} { // Main, Baseline, encoder default
		t, err := newVideoType(&guidSubtypeH264, m.cfg.Width, m.cfg.Height, m.cfg.FPS)
		if err != nil {
			return err
		}
		t.setU32(&keyMTAvgBitrate, uint32(m.bitrate))
		if profile != 0 {
			t.setU32(&keyMTProfile, profile)
		}
		outErr = hrErr("SetOutputType", m.mft.call(16, 0, uintptr(t.p), 0))
		t.release()
		if outErr == nil {
			set = true
			break
		}
	}
	if !set {
		return outErr
	}

	// Input type: take the encoder's own NV12 type when offered, so strides and
	// other attributes match; otherwise build one.
	for i := 0; i < 8; i++ {
		var tp unsafe.Pointer
		if r := m.mft.call(13, 0, uintptr(i), uintptr(unsafe.Pointer(&tp))); int32(r) < 0 {
			break
		}
		t := comObj{tp}
		var sub windows.GUID
		okSub := t.call(10, uintptr(unsafe.Pointer(&keyMTSubtype)), uintptr(unsafe.Pointer(&sub))) == 0 && sub == guidSubtypeNV12
		if okSub {
			t.setU64(&keyMTFrameSize, pack(uint32(m.cfg.Width), uint32(m.cfg.Height)))
			t.setU64(&keyMTFrameRate, pack(uint32(m.cfg.FPS), 1))
			t.setU64(&keyMTPixelAspect, pack(1, 1))
			t.setU32(&keyMTInterlace, interlaceProgres)
			r := m.mft.call(15, 0, uintptr(t.p), 0)
			t.release()
			if int32(r) >= 0 {
				return nil
			}
			continue
		}
		t.release()
	}
	t, err := newVideoType(&guidSubtypeNV12, m.cfg.Width, m.cfg.Height, m.cfg.FPS)
	if err != nil {
		return err
	}
	defer t.release()
	return hrErr("SetInputType", m.mft.call(15, 0, uintptr(t.p), 0))
}

// begin starts streaming and prepares the output sample.
func (m *mfEncoder) begin() error {
	if err := hrErr("BEGIN_STREAMING", m.mft.call(23, mftMsgBeginStreaming, 0)); err != nil {
		return err
	}
	if err := hrErr("START_OF_STREAM", m.mft.call(23, mftMsgStartOfStream, 0)); err != nil {
		return err
	}
	var si streamInfo
	if err := hrErr("GetOutputStreamInfo", m.mft.call(7, 0, uintptr(unsafe.Pointer(&si)))); err != nil {
		return err
	}
	m.provides = si.Flags&(outputProvidesSamples|0x200) != 0
	if !m.provides {
		m.outCap = int(si.Size)
		if m.outCap < m.cfg.Width*m.cfg.Height*3/2 {
			m.outCap = m.cfg.Width * m.cfg.Height * 3 / 2
		}
		if m.outCap < minOutputBytes/4 {
			m.outCap = minOutputBytes / 4
		}
		var err error
		if m.outSample, m.outBuf, err = newSample(m.outCap); err != nil {
			return err
		}
	}
	m.captureSequenceHeader()
	m.lastKey = time.Now()
	return nil
}

// captureSequenceHeader remembers SPS/PPS from the output media type, used when
// the encoder does not put them in the bitstream.
func (m *mfEncoder) captureSequenceHeader() {
	var tp unsafe.Pointer
	if m.mft.call(18, 0, uintptr(unsafe.Pointer(&tp))) != 0 || tp == nil { // GetOutputCurrentType
		return
	}
	t := comObj{tp}
	defer t.release()
	if hdr, err := t.getBlob(&keyMTSeqHeader); err == nil && len(hdr) > 0 && isAnnexB(hdr) {
		if ps := parameterSets(hdr); ps != nil {
			m.params = ps
		}
	}
}

func (m *mfEncoder) setBitrate(bps int) error {
	if bps < 50_000 {
		bps = 50_000
	}
	m.bitrate = bps
	if m.codec.isNil() {
		return errors.New("vcodec: encoder does not support bitrate changes")
	}
	err := m.codec.capiSetU32(&capiMeanBitrate, uint32(bps))
	if m.info.Hardware {
		m.codec.capiSetU32(&capiMaxBitrate, uint32(bps))
	}
	m.codec.capiSetU32(&capiBufferSize, uint32(bps/2))
	return err
}

// ---- input ----

func (m *mfEncoder) timestamp(ts time.Duration) int64 { return int64(ts / 100) }

// encodeCPU feeds a packed NV12 picture in system memory.
func (m *mfEncoder) encodeCPU(nv12 []byte, ts time.Duration) ([]Packet, error) {
	if m.gpu {
		// Hardware encoder wired to the GPU: upload so that it sees a texture.
		f, err := m.cfg.Device.UploadNV12(nv12, m.cfg.Width, m.cfg.Height)
		if err != nil {
			return nil, err
		}
		return m.encodeTexture(f.Texture, ts)
	}
	size := nv12Size(m.cfg.Width, m.cfg.Height)
	sample, buf, err := newSample(size)
	if err != nil {
		return nil, err
	}
	defer sample.release()
	defer buf.release()
	ptr, _, _, err := buf.lock()
	if err != nil {
		return nil, err
	}
	copy(unsafe.Slice((*byte)(ptr), size), nv12[:size])
	buf.unlock()
	buf.setLen(size)
	sample.setTimes(m.timestamp(ts), m.frameDur)
	return m.submit(sample, ts)
}

// encodeTexture feeds an NV12 D3D11 texture owned by the capture device.
func (m *mfEncoder) encodeTexture(tex unsafe.Pointer, ts time.Duration) ([]Packet, error) {
	if !m.gpu {
		return nil, errors.New("vcodec: encoder has no GPU input")
	}
	var bp unsafe.Pointer
	r, _, _ := procMFCreateDXGIBuf.Call(uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(tex), 0, 0, uintptr(unsafe.Pointer(&bp)))
	if err := hrErr("MFCreateDXGISurfaceBuffer", r); err != nil {
		return nil, err
	}
	buf := comObj{bp}
	defer buf.release()
	buf.setLen(nv12Size(m.cfg.Width, m.cfg.Height))
	var sp unsafe.Pointer
	r, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&sp)))
	if err := hrErr("MFCreateSample", r); err != nil {
		return nil, err
	}
	sample := comObj{sp}
	defer sample.release()
	if err := hrErr("AddBuffer", sample.call(42, uintptr(buf.p))); err != nil {
		return nil, err
	}
	sample.setTimes(m.timestamp(ts), m.frameDur)
	return m.submit(sample, ts)
}

// submit hands a sample to the MFT and collects the resulting packets.
func (m *mfEncoder) submit(sample comObj, ts time.Duration) ([]Packet, error) {
	if m.started.IsZero() {
		m.started = time.Now()
	}
	if time.Since(m.lastKey) >= m.cfg.KeyframeInterval {
		m.forceKey = true
	}
	if m.async {
		return m.submitAsync(sample)
	}
	return m.submitSync(sample)
}

func (m *mfEncoder) applyForceKey() {
	if m.forceKey {
		m.forceKey = false
		if !m.codec.isNil() {
			m.codec.capiSetU32(&capiForceKey, 1)
		}
	}
}

func (m *mfEncoder) submitSync(sample comObj) ([]Packet, error) {
	m.applyForceKey()
	r := m.mft.call(24, 0, uintptr(sample.p), 0) // ProcessInput
	if uint32(r) == hrNotAccepting {
		if err := m.drainSync(); err != nil {
			return nil, err
		}
		r = m.mft.call(24, 0, uintptr(sample.p), 0)
	}
	if err := hrErr("ProcessInput", r); err != nil {
		return nil, err
	}
	if err := m.drainSync(); err != nil {
		return nil, err
	}
	return m.take(), nil
}

// drainSync pulls output until the MFT wants more input.
func (m *mfEncoder) drainSync() error {
	for guard := 0; guard < 64; guard++ {
		_, more, err := m.produce()
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
	return errors.New("vcodec: encoder produced too many outputs for one picture")
}

func (m *mfEncoder) submitAsync(sample comObj) ([]Packet, error) {
	if err := m.pump(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(needInputWait)
	for m.needInput == 0 && time.Now().Before(deadline) {
		time.Sleep(pollInterval)
		if err := m.pump(); err != nil {
			return nil, err
		}
	}
	if m.needInput == 0 {
		m.dropped++ // the encoder is saturated: skip this picture
		return m.take(), nil
	}
	m.applyForceKey()
	if err := hrErr("ProcessInput", m.mft.call(24, 0, uintptr(sample.p), 0)); err != nil {
		return nil, err
	}
	m.needInput--
	m.inFlight++

	wait := outputWait
	if m.timeouts >= maxTimeouts {
		wait = 0 // this encoder buffers pictures: deliver output on later calls
	}
	deadline = time.Now().Add(wait)
	for m.inFlight > 0 && time.Now().Before(deadline) {
		if err := m.pump(); err != nil {
			return nil, err
		}
		if m.inFlight > 0 {
			time.Sleep(pollInterval)
		}
	}
	if m.inFlight > 0 && wait > 0 {
		m.timeouts++
	} else if m.inFlight == 0 {
		m.timeouts = 0
	}
	return m.take(), nil
}

// pump handles all queued events of an asynchronous MFT.
func (m *mfEncoder) pump() error {
	for {
		var ep unsafe.Pointer
		r := m.events.call(3, mfEventNoWait, uintptr(unsafe.Pointer(&ep))) // GetEvent
		if uint32(r) == hrNoEvents {
			return nil
		}
		if err := hrErr("GetEvent", r); err != nil {
			return err
		}
		ev := comObj{ep}
		var typ uint32
		ev.call(33, uintptr(unsafe.Pointer(&typ))) // GetType
		var status int32
		ev.call(35, uintptr(unsafe.Pointer(&status))) // GetStatus
		ev.release()
		if status < 0 {
			return &HRESULTError{Op: "encoder event", HR: uint32(status)}
		}
		switch typ {
		case eventNeedInput:
			m.needInput++
		case eventHaveOut:
			produced, _, err := m.produce()
			if err != nil {
				return err
			}
			if produced && m.inFlight > 0 {
				m.inFlight--
			}
		}
	}
}

// ---- output ----

// produce calls ProcessOutput once. produced reports whether a picture came
// out; more reports whether the caller should call again (synchronous MFTs
// only: an asynchronous MFT announces each output with its own event).
func (m *mfEncoder) produce() (produced, more bool, err error) {
	out, hr := processOutput(m.mft, m.outSample)
	switch {
	case hr == hrNeedMoreInput:
		return false, false, nil
	case hr == hrStreamChange:
		// The output type changed (typically right after the first input).
		// An asynchronous MFT signals the real output with a new event.
		if err := m.renegotiateOutput(); err != nil {
			return false, false, err
		}
		return false, !m.async, nil
	case int32(hr) < 0:
		return false, false, &HRESULTError{Op: "ProcessOutput", HR: hr}
	}
	if out.isNil() {
		return false, false, nil
	}
	perr := m.handleSample(out)
	if m.provides {
		out.release()
	} else {
		m.outBuf.setLen(0) // the MFT expects an empty buffer next time
	}
	return true, !m.async, perr
}

func (m *mfEncoder) renegotiateOutput() error {
	var tp unsafe.Pointer
	if err := hrErr("GetOutputAvailableType", m.mft.call(14, 0, 0, uintptr(unsafe.Pointer(&tp)))); err != nil {
		return err
	}
	t := comObj{tp}
	defer t.release()
	if err := hrErr("SetOutputType", m.mft.call(16, 0, uintptr(t.p), 0)); err != nil {
		return err
	}
	m.captureSequenceHeader()
	return nil
}

// handleSample copies an output sample into a Packet.
func (m *mfEncoder) handleSample(s comObj) error {
	buf, err := s.contiguous()
	if err != nil {
		return err
	}
	defer buf.release()
	ptr, _, n, err := buf.lock()
	if err != nil {
		return err
	}
	if n == 0 || n > 1<<26 {
		buf.unlock()
		return nil
	}
	data := make([]byte, n)
	copy(data, unsafe.Slice((*byte)(ptr), n))
	buf.unlock()
	var ts int64
	s.call(35, uintptr(unsafe.Pointer(&ts))) // GetSampleTime

	if !isAnnexB(data) {
		if conv := avccToAnnexB(data); conv != nil {
			data = conv
		} else {
			return errors.New("vcodec: encoder output is not an Annex-B stream")
		}
	}
	info := inspect(data)
	if info.sps && info.pps {
		m.params = parameterSets(data)
	}
	if info.idr {
		if !(info.sps && info.pps) {
			if m.params == nil {
				m.captureSequenceHeader()
			}
			data = withParameterSets(data, m.params)
		}
		m.lastKey = time.Now()
	}
	m.pending = append(m.pending, Packet{Data: data, Keyframe: info.idr, Timestamp: time.Duration(ts) * 100})
	return nil
}

// avccToAnnexB converts 4-byte length prefixed NAL units to Annex-B; it returns
// nil when the data is not in that form.
func avccToAnnexB(b []byte) []byte {
	out := make([]byte, 0, len(b)+8)
	for len(b) > 0 {
		if len(b) < 5 {
			return nil
		}
		n := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
		if n <= 0 || n > len(b)-4 {
			return nil
		}
		out = append(out, startCode...)
		out = append(out, b[4:4+n]...)
		b = b[4+n:]
	}
	return out
}

func (m *mfEncoder) take() []Packet {
	p := m.pending
	m.pending = nil
	return p
}

// close releases every COM object. Idempotent.
func (m *mfEncoder) close() {
	if !m.mft.isNil() {
		m.mft.call(23, mftMsgEndOfStream, 0)
		m.mft.call(23, mftMsgFlush, 0)
		m.mft.call(23, mftMsgEndStreaming, 0)
		if m.gpu {
			m.mft.call(23, mftMsgSetD3DManager, 0)
		}
	}
	m.outSample.release()
	m.outBuf.release()
	m.events.release()
	m.codec.release()
	m.mft.release()
	if !m.activate.isNil() {
		m.activate.call(34) // ShutdownObject
		m.activate.release()
	}
	m.manager.release()
	*m = mfEncoder{}
}
