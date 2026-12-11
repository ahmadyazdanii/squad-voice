//go:build windows

package engine

import (
	"fmt"
	"hash/fnv"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"squadvoice/internal/screen"
	"squadvoice/internal/share"
	"squadvoice/internal/vcodec"
)

// diagCPUTime returns the CPU time used so far by this process.
func diagCPUTime() time.Duration {
	h, _ := windows.GetCurrentProcess()
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return 0
	}
	ft := func(f windows.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) }
	return time.Duration(ft(k)+ft(u)) * 100
}

func diagPercentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(float64(len(s)-1)*p)]
}

func diagHash(b []byte) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64()
}

// diagLat measures capture-to-decode latency inside one process. Capture and
// decode share the monotonic clock, so no clock offset exists. The encoder
// wrapper remembers the capture time of every picture by its timestamp, and
// when the encoder returns an access unit (possibly later than the input, for
// an asynchronous hardware encoder) files the capture time under a hash of the
// access unit's bytes. The decoder wrapper hashes every access unit it is given
// and, when the decoder yields its first picture, takes now minus the filed
// capture time. Access units that were lost or never decoded give no sample.
type diagLat struct {
	mu        sync.Mutex
	byTS      map[time.Duration]time.Time
	byHash    map[uint64]time.Time
	phase     atomic.Int32
	samples   [3][]time.Duration
	unmatched [3]int
}

func newDiagLat() *diagLat {
	return &diagLat{byTS: map[time.Duration]time.Time{}, byHash: map[uint64]time.Time{}}
}

func (l *diagLat) prune(now time.Time) {
	if len(l.byTS) > 256 {
		for k, v := range l.byTS {
			if now.Sub(v) > 5*time.Second {
				delete(l.byTS, k)
			}
		}
	}
	if len(l.byHash) > 256 {
		for k, v := range l.byHash {
			if now.Sub(v) > 5*time.Second {
				delete(l.byHash, k)
			}
		}
	}
}

type diagEnc struct {
	share.Encoder
	l *diagLat
}

func (e *diagEnc) EncodeFrame(f *screen.Frame, ts time.Duration) ([]vcodec.Packet, error) {
	e.l.mu.Lock()
	e.l.byTS[ts] = f.Captured
	e.l.prune(time.Now())
	e.l.mu.Unlock()
	pk, err := e.Encoder.EncodeFrame(f, ts)
	if len(pk) > 0 {
		e.l.mu.Lock()
		for i := range pk {
			if c, ok := e.l.byTS[pk[i].Timestamp]; ok {
				e.l.byHash[diagHash(pk[i].Data)] = c
			}
		}
		e.l.mu.Unlock()
	}
	return pk, err
}

type diagDec struct {
	share.Decoder
	l *diagLat
}

func (d *diagDec) Decode(au []byte, fn func(*vcodec.Frame)) error {
	h := diagHash(au)
	first := true
	return d.Decoder.Decode(au, func(f *vcodec.Frame) {
		if first {
			first = false
			now := time.Now()
			d.l.mu.Lock()
			if c, ok := d.l.byHash[h]; ok {
				p := d.l.phase.Load()
				if p >= 0 && int(p) < len(d.l.samples) {
					d.l.samples[p] = append(d.l.samples[p], now.Sub(c))
				}
				delete(d.l.byHash, h)
			} else if p := d.l.phase.Load(); p >= 0 && int(p) < len(d.l.unmatched) {
				d.l.unmatched[p]++
			}
			d.l.mu.Unlock()
		}
		fn(f)
	})
}

// TestShareDiag runs the real pipeline (real screen capture, the default
// encoder, the real decoder, the real server over loopback) and prints a
// report. It needs a desktop and is opt-in:
//
//	SQUADVOICE_DIAG=1 go test ./internal/engine -run TestShareDiag -v -count=1
//
// Nothing is written to disk, shown on screen or sent to the desktop.
func TestShareDiag(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to run the real screen share diagnostic")
	}
	requireVideo(t)
	if !screen.IsSupported() {
		t.Skip("Windows.Graphics.Capture is not supported here")
	}

	runtime.GC()
	time.Sleep(200 * time.Millisecond)
	baseG := runtime.NumGoroutine()

	lat := newDiagLat()
	in := newLossy(0)
	setLoss := func(p float64) { in.mu.Lock(); in.p = p; in.mu.Unlock() }

	// Alice hosts and shares through the default backend (real capture); Bob is
	// the guest, watches with the real decoder and talks.
	alice := newNodeAt(t, "Alice", t.TempDir(), false, nil, false, func(o *Options) {
		o.NewEncoder = func(c vcodec.EncoderConfig) (share.Encoder, error) {
			e, err := vcodec.NewEncoder(c)
			if err != nil {
				return nil, err
			}
			return &diagEnc{Encoder: e, l: lat}, nil
		}
	})
	bob := newNodeAt(t, "Bob", t.TempDir(), false, nil, false, func(o *Options) {
		o.VideoDropIn = in.drop
		o.NewDecoder = func() (share.Decoder, error) {
			d, err := vcodec.NewDecoder()
			if err != nil {
				return nil, err
			}
			return &diagDec{Decoder: d, l: lat}, nil
		}
	})
	room(t, alice, bob)
	waitFor(t, "audio", func() bool { return bob.fac.c() != nil && alice.fac.r() != nil })
	waitCaps(t, alice)

	srcs, err := alice.e.ShareSources()
	if err != nil {
		t.Fatal(err)
	}
	var mon ShareSource
	for _, s := range srcs {
		if !s.Window && s.Primary {
			mon = s
		}
	}
	if mon.ID == "" {
		t.Skip("no primary monitor")
	}
	t.Logf("primary monitor %q %dx%d, %d logical CPUs", mon.Name, mon.W, mon.H, runtime.NumCPU())

	bob.fac.c().setAmp(0.3)
	waitFor(t, "Alice hears Bob", func() bool { return alice.sizeCount() > 20 })

	if err := alice.e.StartShare(mon.ID, "auto", true); err != nil {
		t.Fatal(err)
	}
	sh := alice.sharerOf()
	aliceID := bob.uid("Alice")
	bobID := alice.uid("Bob")
	if err := bob.e.Watch(aliceID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first picture", func() bool { img, _, _ := bob.e.VideoFrame(aliceID); return img != nil })
	time.Sleep(1500 * time.Millisecond) // settle: rate control, first keyframes

	type phase struct {
		name string
		loss float64
	}
	phases := []phase{{"A clean link", 0}, {"B 3% loss", 0.03}, {"C 10% loss", 0.10}}
	const dur = 8 * time.Second
	cores := float64(runtime.NumCPU())
	var out strings.Builder
	line := func(f string, a ...any) { fmt.Fprintf(&out, f+"\n", a...) }

	for pi, ph := range phases {
		setLoss(ph.loss)
		lat.phase.Store(int32(pi))
		_, v0, _ := bob.e.VideoFrame(aliceID)
		s0 := sh.Stats()
		down0 := bob.e.Snapshot().Data.VideoDownBytes
		alice.tapMu.Lock()
		from := len(alice.pkts)
		alice.tapMu.Unlock()
		seen0, lost0 := in.seen.Load(), in.lost.Load()
		cpu0 := diagCPUTime()
		begin := time.Now()

		var lossSum, lossN, lossMax int
		var queueMax int
		var stalls int
		tick := time.NewTicker(250 * time.Millisecond)
		for time.Since(begin) < dur {
			<-tick.C
			_, st, _ := bob.e.VideoFrame(aliceID)
			if st.LossPct >= 0 {
				lossSum += st.LossPct
				lossN++
				lossMax = max(lossMax, st.LossPct)
			}
			if st.State != share.ViewerLive {
				stalls++
			}
			queueMax = max(queueMax, sh.Stats().QueueMs)
		}
		tick.Stop()
		elapsed := time.Since(begin)
		cpu := diagCPUTime() - cpu0
		lat.phase.Store(-1)
		_, v1, _ := bob.e.VideoFrame(aliceID)
		s1 := sh.Stats()
		down1 := bob.e.Snapshot().Data.VideoDownBytes

		// Voice from Bob to Alice during this phase.
		alice.tapMu.Lock()
		var prev time.Time
		var gap time.Duration
		nv := 0
		for _, p := range alice.pkts[from:] {
			if p.user != bobID || p.at.Before(begin) {
				continue
			}
			if !prev.IsZero() {
				gap = max(gap, p.at.Sub(prev))
			}
			prev = p.at
			nv++
		}
		alice.tapMu.Unlock()

		lat.mu.Lock()
		ls := append([]time.Duration(nil), lat.samples[pi]...)
		un := lat.unmatched[pi]
		lat.mu.Unlock()

		decoded := v1.Frames - v0.Frames
		sent := s1.Frames - s0.Frames
		secs := elapsed.Seconds()
		avgLoss := 0.0
		if lossN > 0 {
			avgLoss = float64(lossSum) / float64(lossN)
		}
		ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
		line("--- phase %s (%.1f s) ---", ph.name, secs)
		line("  encoder            %s (hardware=%v gpuInput=%v adapter %q)", s1.Encoder.Name, s1.Encoder.Hardware, s1.Encoder.GPUInput, s1.Encoder.Adapter)
		line("  resolution         encoded %dx%d, viewer picture %dx%d, target %d fps, quality %d, encoder restarts %d",
			s1.W, s1.H, v1.W, v1.H, s1.FPS, s1.Quality, s1.Restarts-s0.Restarts)
		line("  decoded fps        %.1f (%d frames decoded, %d encoded by the sharer = %.1f fps; %d not shown)",
			float64(decoded)/secs, decoded, sent, float64(sent)/secs, int64(sent)-int64(decoded))
		line("  bitrate            %.0f kbps received by the viewer, sharer-measured %d kbps (target %d), max pacer queue %d ms",
			float64(down1-down0)*8/secs/1000, s1.Kbps, s1.TargetKbps, queueMax)
		line("  loss               injected %d of %d video packets (%.1f%%); viewer loss before repair avg %.1f%% max %d%% (sampled 4/s); sharer-reported %d%%",
			in.lost.Load()-lost0, in.seen.Load()-seen0,
			100*float64(in.lost.Load()-lost0)/float64(max(1, in.seen.Load()-seen0)), avgLoss, lossMax, s1.LossPct)
		line("  repair             repaired packets %d, packets given up %d, decode errors %d",
			v1.Repaired-v0.Repaired, v1.PacketsLost-v0.PacketsLost, v1.DecodeErrors-v0.DecodeErrors)
		line("  keyframes          viewer requests %d (chain breaks), keyframes sent %d, viewer not live in %d of %d samples",
			v1.KeyframeRequests-v0.KeyframeRequests, s1.Keyframes-s0.Keyframes, stalls, int(secs*4))
		line("  latency c->decode  p50 %.1f ms, p95 %.1f ms, max %.1f ms (%d samples, %d decoded access units without a match)",
			ms(diagPercentile(ls, 0.5)), ms(diagPercentile(ls, 0.95)), ms(diagPercentile(ls, 1)), len(ls), un)
		line("  process CPU        %.1f%% of one core, %.1f%% of all %d logical CPUs (host + guest + test in one process)",
			100*cpu.Seconds()/secs, 100*cpu.Seconds()/secs/cores, int(cores))
		line("  voice Bob->Alice   %d packets (%.0f/s, 50 expected), largest inter-arrival gap %v",
			nv, float64(nv)/secs, gap.Round(time.Millisecond))
		if nv < int(secs*50*8/10) {
			t.Errorf("phase %s: only %d voice packets", ph.name, nv)
		}
	}
	setLoss(0)

	alice.e.StopShare()
	bob.e.Watch(aliceID, false)
	alice.e.Leave()
	bob.e.Leave()
	alice.e.Close()
	bob.e.Close()
	if alice.e.IsSharing() {
		t.Error("still sharing after Leave")
	}

	deadline := time.Now().Add(5 * time.Second)
	var now int
	ok := false
	for time.Now().Before(deadline) {
		runtime.GC()
		if now = runtime.NumGoroutine(); now <= baseG+1 {
			ok = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	line("--- teardown ---")
	line("  goroutines         baseline %d, after Leave+Close %d (back to baseline: %v)", baseG, now, ok)
	t.Log("\n" + out.String())
	if !ok {
		buf := make([]byte, 1<<16)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("goroutines: %d before, %d after\n%s", baseG, now, buf)
	}
}
