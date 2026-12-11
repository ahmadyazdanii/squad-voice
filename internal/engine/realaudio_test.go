package engine

import (
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"squadvoice/internal/config"
)

func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u); err != nil {
		t.Fatal(err)
	}
	ft := func(f windows.Filetime) time.Duration {
		return time.Duration(*(*int64)(unsafe.Pointer(&f))) * 100
	}
	return ft(k) + ft(u)
}

// TestRealAudioMeasurement runs a host with the real microphone and speakers
// (muted output, nothing stored) against a fake-audio guest for 20 s and
// reports CPU use. Opt in with SQUADVOICE_AUDIO=1.
func TestRealAudioMeasurement(t *testing.T) {
	if os.Getenv("SQUADVOICE_AUDIO") != "1" {
		t.Skip("set SQUADVOICE_AUDIO=1 to run")
	}
	host := newNodeWith(t, "Host", func(s *config.Settings) {
		s.NoiseMode, s.AutoGain = config.NoiseAI, true
		s.MasterVolume = 0
		s.GateThresholdDB = -80
	}, true)
	guest := newNode(t, "Guest", nil)
	room(t, host, guest)
	guest.fac.c().setAmp(0.3)
	time.Sleep(2 * time.Second) // let streams and buffers settle
	hostID := host.e.Snapshot().Self.ID
	rm := guest.e.remoteByID(hostID)
	var before struct{ rx uint64 }
	if rm != nil {
		before.rx = rm.buf.Stats().Received
	}
	c0, w0 := cpuTime(t), time.Now()
	time.Sleep(20 * time.Second)
	c1, w1 := cpuTime(t), time.Now()
	snap := host.e.Snapshot()
	t.Logf("process CPU: %.2f%% of one core over %v (includes the fake guest, server, codec for both)",
		float64(c1-c0)/float64(w1.Sub(w0))*100, w1.Sub(w0).Round(time.Millisecond))
	t.Logf("host audio error: %q, mic level %.1f dBFS, peak %.1f", snap.AudioError, snap.MicLevelDB, snap.MicPeakDB)
	if rm == nil {
		t.Log("guest never created a playback buffer for the host: the host mic sent nothing")
		return
	}
	st := rm.buf.Stats()
	t.Logf("guest received %d frames from the host mic (expected ~1000 at 50/s); played %d recovered %d concealed %d late %d dropped %d skipped %d overflows %d runouts %d decodeErr %d jitter %.1f ms target %d frames",
		st.Received-before.rx, st.Played, st.Recovered, st.Concealed, st.Late, st.Dropped, st.Skipped, st.Overflows, st.RunOuts, st.DecodeErrors, st.JitterMs, st.TargetFrames)
}
