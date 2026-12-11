//go:build windows

package vcodec

import (
	"bytes"
	"errors"
	"math"
	"math/rand"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"squadvoice/internal/screen"
)

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	user32                    = windows.NewLazySystemDLL("user32.dll")
	procGetProcessHandleCount = kernel32.NewProc("GetProcessHandleCount")
	procGetGuiResources       = user32.NewProc("GetGuiResources")
)

func resourceCounts() (handles, gdi, usr uint32) {
	h, _ := windows.GetCurrentProcess()
	procGetProcessHandleCount.Call(uintptr(h), uintptr(unsafe.Pointer(&handles)))
	g, _, _ := procGetGuiResources.Call(uintptr(h), 0)
	u, _, _ := procGetGuiResources.Call(uintptr(h), 1)
	return handles, uint32(g), uint32(u)
}

// requireMF skips when Media Foundation or the Microsoft codecs are missing.
func requireMF(t *testing.T) {
	t.Helper()
	if err := startMF(); err != nil {
		t.Skipf("media foundation unavailable: %v", err)
	}
	stopMF()
}

func newSoftwareEncoder(t *testing.T, w, h, fps, bitrate int) *Encoder {
	t.Helper()
	requireMF(t)
	e, err := NewEncoder(EncoderConfig{Width: w, Height: h, FPS: fps, Bitrate: bitrate})
	if err != nil {
		t.Skipf("software encoder unavailable: %v", err)
	}
	t.Cleanup(e.Close)
	if e.Info().Hardware {
		t.Fatal("software config selected a hardware encoder")
	}
	return e
}

func newDecoder(t *testing.T) *Decoder {
	t.Helper()
	requireMF(t)
	d, err := NewDecoder()
	if err != nil {
		t.Skipf("decoder unavailable: %v", err)
	}
	t.Cleanup(d.Close)
	return d
}

// psnrLuma compares the luma plane of a decoded frame with packed NV12.
func psnrLuma(f *Frame, nv12 []byte, w, h int) float64 {
	var sum float64
	for y := 0; y < h; y++ {
		row := f.Y[y*f.YStride : y*f.YStride+w]
		ref := nv12[y*w : (y+1)*w]
		for x := range row {
			d := float64(int(row[x]) - int(ref[x]))
			sum += d * d
		}
	}
	if sum == 0 {
		return 99
	}
	mse := sum / float64(w*h)
	return 10 * math.Log10(255*255/mse)
}

type decoded struct {
	w, h int
	psnr float64
	n    int
}

// roundTrip encodes n pictures with enc (feeding each through feed) and decodes
// them, comparing the last decoded picture with ref.
func roundTrip(t *testing.T, enc *Encoder, dec *Decoder, src *screen.SyntheticSource, n int, feed func(nv12 []byte, i int) ([]Packet, error)) (decoded, []Packet) {
	t.Helper()
	var res decoded
	var all []Packet
	var buf []byte
	for i := 0; i < n; i++ {
		buf = src.Fill(buf, i)
		pk, err := feed(buf, i)
		if err != nil {
			t.Fatalf("encode %d: %v", i, err)
		}
		for _, p := range pk {
			all = append(all, p)
			err := dec.Decode(p.Data, func(f *Frame) {
				res.n++
				res.w, res.h = f.Width, f.Height
				res.psnr = psnrLuma(f, buf, src.W, src.H)
			})
			if err != nil {
				t.Fatalf("decode packet %d: %v", i, err)
			}
		}
	}
	return res, all
}

func TestSoftwareRoundTripStatic(t *testing.T) {
	for _, sz := range [][2]int{{320, 180}, {854, 480}, {1280, 720}, {1920, 1080}} {
		w, h := sz[0], sz[1]
		enc := newSoftwareEncoder(t, w, h, 30, 3_000_000)
		dec := newDecoder(t)
		src := screen.NewSyntheticSource(w, h)
		src.Static = true
		start := time.Now()
		res, pk := roundTrip(t, enc, dec, src, 30, func(b []byte, i int) ([]Packet, error) {
			return enc.EncodeNV12(b, time.Duration(i)*33*time.Millisecond)
		})
		if res.n < 20 {
			t.Fatalf("%dx%d: only %d pictures decoded from %d packets", w, h, res.n, len(pk))
		}
		if res.w != w || res.h != h {
			t.Errorf("%dx%d: decoded %dx%d", w, h, res.w, res.h)
		}
		if res.psnr < 30 {
			t.Errorf("%dx%d: PSNR %.1f dB < 30", w, h, res.psnr)
		}
		if len(pk) == 0 || !pk[0].Keyframe || !HasParameterSets(pk[0].Data) {
			t.Errorf("%dx%d: first packet is not an IDR with SPS/PPS", w, h)
		}
		t.Logf("%dx%d software: %d pictures, PSNR %.1f dB, %.1f ms/frame total, encoder %q", w, h, res.n, res.psnr,
			float64(time.Since(start).Milliseconds())/30, enc.Info().Name)
	}
}

func hardwareEncoder(t *testing.T, w, h, fps, bitrate int) (*Encoder, *screen.Device) {
	t.Helper()
	requireMF(t)
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	dev, err := screen.OpenDefaultDevice()
	if err != nil {
		t.Skipf("no GPU device: %v", err)
	}
	t.Cleanup(dev.Close)
	e, err := NewEncoder(EncoderConfig{Width: w, Height: h, FPS: fps, Bitrate: bitrate, Device: dev})
	if err != nil {
		t.Skipf("encoder unavailable: %v", err)
	}
	t.Cleanup(e.Close)
	if !e.Info().Hardware {
		t.Skipf("no hardware encoder for adapter %q (fell back to %q)", dev.AdapterName(), e.Info().Name)
	}
	return e, dev
}

func TestHardwareRoundTripStatic(t *testing.T) {
	for _, sz := range [][2]int{{640, 360}, {1280, 720}, {1920, 1080}} {
		w, h := sz[0], sz[1]
		enc, dev := hardwareEncoder(t, w, h, 30, 3_000_000)
		dec := newDecoder(t)
		src := screen.NewSyntheticSource(w, h)
		src.Static = true
		res, pk := roundTrip(t, enc, dec, src, 30, func(b []byte, i int) ([]Packet, error) {
			f, err := dev.UploadNV12(b, w, h) // GPU texture path
			if err != nil {
				return nil, err
			}
			return enc.EncodeFrame(f, time.Duration(i)*33*time.Millisecond)
		})
		if res.n < 20 {
			t.Fatalf("%dx%d: only %d pictures decoded from %d packets", w, h, res.n, len(pk))
		}
		if res.w != w || res.h != h || res.psnr < 30 {
			t.Errorf("%dx%d: decoded %dx%d PSNR %.1f", w, h, res.w, res.h, res.psnr)
		}
		if !pk[0].Keyframe || !HasParameterSets(pk[0].Data) {
			t.Errorf("first hardware packet lacks IDR+SPS/PPS")
		}
		t.Logf("%dx%d hardware %q (gpu input %v): %d pictures, PSNR %.1f dB", w, h, enc.Info().Name, enc.Info().GPUInput, res.n, res.psnr)
		enc.Close()
		dev.Close()
	}
}

func testKeyframes(t *testing.T, enc *Encoder, feed func(b []byte, i int) ([]Packet, error)) {
	src := screen.NewSyntheticSource(enc.cfg.Width, enc.cfg.Height)
	var buf []byte
	var keyAt []int
	var total int
	for i := 0; i < 40; i++ {
		if i == 20 {
			enc.RequestKeyframe()
		}
		buf = src.Fill(buf, i)
		pk, err := feed(buf, i)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pk {
			if p.Keyframe {
				keyAt = append(keyAt, total)
				if !HasParameterSets(p.Data) {
					t.Errorf("packet %d is an IDR without SPS/PPS", total)
				}
			}
			total++
		}
	}
	if len(keyAt) != 2 || keyAt[0] != 0 {
		t.Fatalf("keyframes at packets %v of %d, want [0 and one near 20]", keyAt, total)
	}
	if keyAt[1] < 19 || keyAt[1] > 23 {
		t.Errorf("forced keyframe appeared at packet %d, requested at picture 20", keyAt[1])
	}
}

func TestSoftwareForcedKeyframe(t *testing.T) {
	enc := newSoftwareEncoder(t, 640, 360, 30, 1_500_000)
	testKeyframes(t, enc, func(b []byte, i int) ([]Packet, error) {
		return enc.EncodeNV12(b, time.Duration(i)*33*time.Millisecond)
	})
}

func TestHardwareForcedKeyframe(t *testing.T) {
	enc, _ := hardwareEncoder(t, 640, 360, 30, 1_500_000)
	testKeyframes(t, enc, func(b []byte, i int) ([]Packet, error) {
		return enc.EncodeNV12(b, time.Duration(i)*33*time.Millisecond)
	})
}

func testBitrateChange(t *testing.T, enc *Encoder, maxRatio float64) {
	src := screen.NewSyntheticSource(enc.cfg.Width, enc.cfg.Height)
	var buf []byte
	run := func(from, n int) int {
		bytes := 0
		for i := from; i < from+n; i++ {
			buf = src.Fill(buf, i)
			pk, err := enc.EncodeNV12(buf, time.Duration(i)*33*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range pk {
				bytes += len(p.Data)
			}
		}
		return bytes
	}
	run(0, 60) // warm up
	high := run(60, 60)
	if err := enc.SetBitrate(250_000); err != nil {
		t.Fatalf("SetBitrate: %v", err)
	}
	run(120, 120) // rate control converges within a couple of seconds
	low := run(240, 60)
	hk, lk := float64(high)*8/2/1000, float64(low)*8/2/1000 // kbps over 2 s
	t.Logf("%s: %.0f kbps at 1000k target, %.0f kbps after change to 250k", enc.Info().Name, hk, lk)
	if lk > hk*maxRatio {
		t.Errorf("bitrate change had little effect: %.0f -> %.0f kbps", hk, lk)
	}
}

func TestSoftwareBitrateChange(t *testing.T) {
	testBitrateChange(t, newSoftwareEncoder(t, 1280, 720, 30, 1_000_000), 0.5)
}

func TestHardwareBitrateChange(t *testing.T) {
	enc, _ := hardwareEncoder(t, 1280, 720, 30, 1_000_000)
	// Quick Sync floors at roughly 450 kbps for this busy 720p content.
	testBitrateChange(t, enc, 0.85)
}

func TestDecoderRejectsBadStreams(t *testing.T) {
	dec := newDecoder(t)
	nop := func(*Frame) {}
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	sc := startCode

	for name, au := range map[string][]byte{
		"oversize 16384x16384": cat(sc, baselineSPS(1024, 1024), sc, []byte{0x68, 0xCE, 0x3C, 0x80}, sc, []byte{0x65, 0x88, 0x84, 0x00}),
		"oversize 1936x1088":   cat(sc, baselineSPS(121, 68), sc, []byte{0x68, 0xCE, 0x3C, 0x80}),
		"not annex b":          {1, 2, 3, 4, 5, 6, 7, 8},
		"empty":                {},
		"unparsable sps":       cat(sc, []byte{0x67, 0x64, 0x00}),
	} {
		if err := dec.Decode(au, nop); !errors.Is(err, ErrBadStream) {
			t.Errorf("%s: err = %v, want ErrBadStream", name, err)
		}
	}
	if s := dec.Stats(); s.Rejected < 5 {
		t.Errorf("rejected counter %d", s.Rejected)
	}

	// Random garbage, with and without start codes, must never crash.
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 300; i++ {
		b := make([]byte, 1+rng.Intn(3000))
		rng.Read(b)
		switch i % 3 {
		case 1:
			copy(b, []byte{0, 0, 0, 1})
		case 2:
			copy(b, []byte{0, 0, 1, 0x65})
		}
		dec.Decode(b, nop)
	}

	// The decoder still works afterwards.
	enc := newSoftwareEncoder(t, 320, 180, 30, 1_000_000)
	src := screen.NewSyntheticSource(320, 180)
	src.Static = true
	res, _ := roundTrip(t, enc, dec, src, 15, func(b []byte, i int) ([]Packet, error) {
		return enc.EncodeNV12(b, time.Duration(i)*33*time.Millisecond)
	})
	if res.n == 0 || res.psnr < 30 {
		t.Errorf("decoder did not recover after garbage: %+v (stats %+v)", res, dec.Stats())
	}
}

func TestDecoderTruncatedAndCorruptKeyframes(t *testing.T) {
	enc := newSoftwareEncoder(t, 640, 360, 30, 1_500_000)
	dec := newDecoder(t)
	src := screen.NewSyntheticSource(640, 360)
	var buf []byte
	var packets []Packet
	for i := 0; i < 10; i++ {
		buf = src.Fill(buf, i)
		pk, err := enc.EncodeNV12(buf, time.Duration(i)*33*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		packets = append(packets, pk...)
	}
	rng := rand.New(rand.NewSource(3))
	for round := 0; round < 40; round++ {
		for _, p := range packets {
			b := append([]byte(nil), p.Data...)
			switch round % 3 {
			case 0:
				b = b[:rng.Intn(len(b))+1]
			case 1:
				for k := 0; k < 8; k++ {
					b[rng.Intn(len(b))] ^= byte(1 << uint(rng.Intn(8)))
				}
			case 2:
				b = b[rng.Intn(len(b)):]
			}
			dec.Decode(b, func(*Frame) {})
		}
	}
	t.Logf("decoder stats after corruption: %+v", dec.Stats())
}

func TestEncoderDecoderCyclesDoNotLeak(t *testing.T) {
	requireMF(t)
	src := screen.NewSyntheticSource(320, 180)
	nv12 := src.Fill(nil, 0)
	cycle := func() {
		e, err := NewEncoder(EncoderConfig{Width: 320, Height: 180, FPS: 30, Bitrate: 500_000})
		if err != nil {
			t.Skipf("encoder unavailable: %v", err)
		}
		d, err := NewDecoder()
		if err != nil {
			e.Close()
			t.Skipf("decoder unavailable: %v", err)
		}
		for i := 0; i < 4; i++ {
			pk, err := e.EncodeNV12(nv12, time.Duration(i)*33*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range pk {
				d.Decode(p.Data, func(*Frame) {})
			}
		}
		e.Close()
		d.Close()
	}
	for i := 0; i < 3; i++ {
		cycle() // warm up
	}
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	h0, g0, u0 := resourceCounts()
	for i := 0; i < 20; i++ {
		cycle()
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	h1, g1, u1 := resourceCounts()
	t.Logf("20 cycles: handles %d -> %d, GDI %d -> %d, USER %d -> %d, Go heap %d -> %d KiB",
		h0, h1, g0, g1, u0, u1, m0.HeapAlloc>>10, m1.HeapAlloc>>10)
	if h1 > h0+10 || g1 > g0+2 || u1 > u0+2 {
		t.Errorf("resource growth: handles %d->%d GDI %d->%d USER %d->%d", h0, h1, g0, g1, u0, u1)
	}
	if m1.HeapAlloc > m0.HeapAlloc+8<<20 {
		t.Errorf("Go heap grew from %d to %d bytes", m0.HeapAlloc, m1.HeapAlloc)
	}
}

func TestHardwareCyclesDoNotLeak(t *testing.T) {
	hardwareEncoder(t, 320, 180, 30, 500_000) // skips when there is no hardware encoder
	cycle := func() {
		dev, err := screen.OpenDefaultDevice()
		if err != nil {
			t.Skip(err)
		}
		e, err := NewEncoder(EncoderConfig{Width: 320, Height: 180, FPS: 30, Bitrate: 500_000, Device: dev})
		if err != nil {
			dev.Close()
			t.Skip(err)
		}
		nv12 := screen.NewSyntheticSource(320, 180).Fill(nil, 0)
		for i := 0; i < 3; i++ {
			f, err := dev.UploadNV12(nv12, 320, 180)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.EncodeFrame(f, time.Duration(i)*33*time.Millisecond); err != nil {
				t.Fatal(err)
			}
		}
		e.Close()
		dev.Close()
	}
	for i := 0; i < 3; i++ {
		cycle()
	}
	runtime.GC()
	h0, g0, u0 := resourceCounts()
	for i := 0; i < 20; i++ {
		cycle()
	}
	runtime.GC()
	h1, g1, u1 := resourceCounts()
	t.Logf("20 hardware cycles: handles %d -> %d, GDI %d -> %d, USER %d -> %d", h0, h1, g0, g1, u0, u1)
	// The Intel Quick Sync MFT keeps about 3 kernel handles per activation even
	// when we only activate and release it, so allow a small per-cycle growth.
	if h1 > h0+6*20 || g1 > g0+2 || u1 > u0+4 {
		t.Errorf("resource growth: handles %d->%d GDI %d->%d USER %d->%d", h0, h1, g0, g1, u0, u1)
	}
}

func TestEncoderValidation(t *testing.T) {
	requireMF(t)
	for _, c := range []EncoderConfig{{Width: 15, Height: 100}, {Width: 100, Height: 15}, {Width: 1922, Height: 1080}, {Width: 641, Height: 360}, {Width: 640, Height: 361}} {
		if _, err := NewEncoder(c); !errors.Is(err, ErrBadSize) {
			t.Errorf("%dx%d: err = %v, want ErrBadSize", c.Width, c.Height, err)
		}
	}
	e := newSoftwareEncoder(t, 320, 180, 30, 500_000)
	if _, err := e.EncodeNV12(make([]byte, 10), 0); !errors.Is(err, ErrBadSize) {
		t.Errorf("short input: %v", err)
	}
	e.Close()
	e.Close()
	if _, err := e.EncodeNV12(make([]byte, 320*180*3/2), 0); !errors.Is(err, ErrClosed) {
		t.Errorf("after close: %v", err)
	}
}

func TestSafetyKeyframe(t *testing.T) {
	requireMF(t)
	enc, err := NewEncoder(EncoderConfig{Width: 320, Height: 180, FPS: 30, Bitrate: 500_000, KeyframeInterval: 600 * time.Millisecond})
	if err != nil {
		t.Skipf("encoder unavailable: %v", err)
	}
	defer enc.Close()
	src := screen.NewSyntheticSource(320, 180)
	var buf []byte
	keys := 0
	begin := time.Now()
	for i := 0; time.Since(begin) < 2*time.Second; i++ {
		buf = src.Fill(buf, i)
		pk, err := enc.EncodeNV12(buf, time.Since(begin))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pk {
			if p.Keyframe {
				keys++
				if !HasParameterSets(p.Data) {
					t.Error("safety keyframe without SPS/PPS")
				}
			}
		}
		time.Sleep(33 * time.Millisecond)
	}
	if keys < 3 || keys > 5 {
		t.Errorf("got %d keyframes in 2 s with a 600 ms safety interval, want 3 or 4", keys)
	}
}

func TestSoftwareEncoderTakesGPUFrames(t *testing.T) {
	requireMF(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dev, err := screen.OpenDefaultDevice()
	if err != nil {
		t.Skipf("no GPU device: %v", err)
	}
	defer dev.Close()
	enc, err := NewEncoder(EncoderConfig{Width: 640, Height: 360, FPS: 30, Bitrate: 2_000_000, Device: dev, ForceSoftware: true})
	if err != nil {
		t.Skip(err)
	}
	defer enc.Close()
	if enc.Info().Hardware {
		t.Fatal("ForceSoftware selected hardware")
	}
	dec := newDecoder(t)
	src := screen.NewSyntheticSource(640, 360)
	src.Static = true
	res, _ := roundTrip(t, enc, dec, src, 20, func(b []byte, i int) ([]Packet, error) {
		f, err := dev.UploadNV12(b, 640, 360)
		if err != nil {
			return nil, err
		}
		return enc.EncodeFrame(f, time.Duration(i)*33*time.Millisecond) // read back to CPU inside
	})
	if res.n < 10 || res.psnr < 30 {
		t.Errorf("GPU frame through software encoder: %+v", res)
	}
}
