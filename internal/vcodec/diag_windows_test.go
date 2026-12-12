//go:build windows

package vcodec

import (
	"os"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"squadvoice/internal/screen"
)

// cpuTime returns the CPU time used so far by this process.
func cpuTime() time.Duration {
	h, _ := windows.GetCurrentProcess()
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return 0
	}
	ft := func(f windows.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) }
	return time.Duration(ft(k)+ft(u)) * 100
}

func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(float64(len(s)-1)*p)]
}

// diagRun accumulates measurements of one scenario.
type diagRun struct {
	mu        sync.Mutex
	encode    []time.Duration
	bytes     int
	keyframes int
	packets   int
}

func (r *diagRun) add(d time.Duration, pk []Packet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.encode = append(r.encode, d)
	for _, p := range pk {
		r.bytes += len(p.Data)
		r.packets++
		if p.Keyframe {
			r.keyframes++
		}
	}
}

func (r *diagRun) report(t *testing.T, name string, dur time.Duration, cpu time.Duration, extra string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cores := float64(runtime.NumCPU())
	t.Logf("%-34s encode ms/frame p50 %.2f p95 %.2f (%d frames) | %.0f kbps (%d packets, %d IDR) | process CPU %.1f%% of one core (%.1f%% of %d logical CPUs) %s",
		name,
		float64(percentile(r.encode, 0.5).Microseconds())/1000, float64(percentile(r.encode, 0.95).Microseconds())/1000, len(r.encode),
		float64(r.bytes)*8/dur.Seconds()/1000, r.packets, r.keyframes,
		100*cpu.Seconds()/dur.Seconds(), 100*cpu.Seconds()/dur.Seconds()/cores, int(cores), extra)
}

// TestDiag measures the real pipeline. It needs a desktop and is opt-in:
//
//	SQUADVOICE_DIAG=1 go test -run TestDiag -v ./internal/vcodec
func TestDiag(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to run the capture + encode diagnostic")
	}
	requireMF(t)
	if !screen.IsSupported() {
		t.Skip("Windows.Graphics.Capture is not supported here")
	}
	srcs, err := screen.Sources()
	if err != nil {
		t.Fatal(err)
	}
	var mon screen.Source
	for _, s := range srcs {
		if s.Kind == screen.KindMonitor && s.Primary {
			mon = s
		}
	}
	if mon.ID == "" {
		t.Skip("no primary monitor")
	}
	t.Logf("primary monitor %q, %dx%d, %d logical CPUs", mon.Name, mon.Width, mon.Height, runtime.NumCPU())

	const dur = 5 * time.Second
	profiles := []struct {
		name          string
		w, h, bitrate int
		software      bool
	}{
		{"1080p30 4000k (auto encoder)", 1920, 1080, 4_000_000, false},
		{"720p30 2000k (auto encoder)", 1280, 720, 2_000_000, false},
		{"720p30 2000k (software encoder)", 1280, 720, 2_000_000, true},
	}
	for _, pr := range profiles {
		var enc atomic.Pointer[Encoder]
		var run diagRun
		var start atomic.Int64
		c, err := screen.Start(mon, screen.Options{MaxW: pr.w, MaxH: pr.h, FPS: 30, Cursor: true}, screen.Handler{
			OnFrame: func(f *screen.Frame) {
				e := enc.Load()
				if e == nil || start.Load() == 0 {
					return
				}
				t0 := time.Now()
				pk, err := e.EncodeFrame(f, time.Duration(t0.UnixNano()-start.Load()))
				if err != nil {
					t.Errorf("encode: %v", err)
					return
				}
				run.add(time.Since(t0), pk)
			},
		})
		if err != nil {
			t.Fatalf("%s: capture: %v", pr.name, err)
		}
		w, h := c.OutputSize()
		e, err := NewEncoder(EncoderConfig{Width: w, Height: h, FPS: 30, Bitrate: pr.bitrate, Device: c.Device(), ForceSoftware: pr.software})
		if err != nil {
			c.Stop()
			t.Fatalf("%s: encoder: %v", pr.name, err)
		}
		enc.Store(e)
		before := c.Stats()
		cpu0 := cpuTime()
		wall := time.Now()
		start.Store(wall.UnixNano())
		time.Sleep(dur)
		cpu := cpuTime() - cpu0
		elapsed := time.Since(wall)
		after := c.Stats()
		start.Store(0)
		info := e.Info()
		dev := c.Device()
		adapter := dev.AdapterName()
		c.Stop()
		e.Close()
		captured := after.Captured - before.Captured
		delivered := after.Delivered - before.Delivered
		run.report(t, pr.name, elapsed, cpu, "")
		t.Logf("%-34s adapter %q | encoder %q hardware=%v gpuInput=%v | output %dx%d | capture %.1f new fps (WGC sends only changed frames), %.1f delivered fps incl. %d idle repeats",
			"", adapter, info.Name, info.Hardware, info.GPUInput, w, h,
			float64(captured)/elapsed.Seconds(), float64(delivered)/elapsed.Seconds(), after.Repeated-before.Repeated)
	}

	// Full-motion content independent of what the desktop does: synthetic
	// pictures uploaded to the GPU at 30 fps through the same encoder.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dev, err := screen.OpenDeviceForMonitor(mon.Monitor)
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	defer dev.Close()
	for _, pr := range profiles[:2] {
		e, err := NewEncoder(EncoderConfig{Width: pr.w, Height: pr.h, FPS: 30, Bitrate: pr.bitrate, Device: dev})
		if err != nil {
			t.Fatal(err)
		}
		src := screen.NewSyntheticSource(pr.w, pr.h)
		var buf []byte
		var run diagRun
		cpu0 := cpuTime()
		begin := time.Now()
		tick := time.NewTicker(time.Second / 30)
		for i := 0; time.Since(begin) < dur; i++ {
			<-tick.C
			buf = src.Fill(buf, i)
			f, err := dev.UploadNV12(buf, pr.w, pr.h)
			if err != nil {
				t.Fatal(err)
			}
			t0 := time.Now()
			pk, err := e.EncodeFrame(f, time.Since(begin))
			if err != nil {
				t.Fatal(err)
			}
			run.add(time.Since(t0), pk)
		}
		tick.Stop()
		elapsed := time.Since(begin)
		cpu := cpuTime() - cpu0
		info := e.Info()
		e.Close()
		run.report(t, "synthetic motion "+pr.name, elapsed, cpu, "")
		t.Logf("%-34s encoder %q hardware=%v (includes the synthetic generator CPU cost)", "", info.Name, info.Hardware)
	}
}
