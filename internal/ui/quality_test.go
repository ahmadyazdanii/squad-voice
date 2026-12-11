package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

func TestQualityLines(t *testing.T) {
	want := []string{
		"Low: uses the least data, about 43 kbit/s while you talk",
		"Medium: recommended, about 51 kbit/s while you talk",
		"High: best sound, about 63 kbit/s while you talk",
	}
	for i, o := range qualityOptions {
		if got := qualityLine(o); got != want[i] {
			t.Errorf("%q, want %q", got, want[i])
		}
	}
}

func TestDataLine(t *testing.T) {
	d := engine.DataView{UpKbps: 50.8, DownKbps: 101.6, UpBytes: 6_100_000, DownBytes: 6_200_000}
	if got, want := dataLine(d), "Now: up 51 kbit/s, down 102 kbit/s. This session: 12.3 MB."; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	for n, want := range map[uint64]string{0: "less than 0.1 MB", 49_999: "less than 0.1 MB", 160_000: "0.2 MB", 2_500_000_000: "2.50 GB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestAutoSensitivityAndMarkerSwitchToManual(t *testing.T) {
	st := config.Open("")
	if !st.Get().AutoSensitivity {
		t.Fatal("automatic by default")
	}
	// Dragging the marker: manual with the dragged value.
	st.Update(manualThreshold(-38))
	if s := st.Get(); s.AutoSensitivity || s.GateThresholdDB != -38 {
		t.Fatalf("after drag: %+v", s)
	}
	// Turning automatic on leaves the manual value stored.
	st.Update(autoSensitivityChange(true, -52))
	if s := st.Get(); !s.AutoSensitivity || s.GateThresholdDB != -38 {
		t.Fatalf("after on: %v %v", s.AutoSensitivity, s.GateThresholdDB)
	}
	// Turning it off keeps the live value in effect.
	st.Update(autoSensitivityChange(false, -52.4))
	if s := st.Get(); s.AutoSensitivity || s.GateThresholdDB != -52 {
		t.Fatalf("after off: %v %v", s.AutoSensitivity, s.GateThresholdDB)
	}
}

// The engine is asked for the settings detail (and so for data and threshold
// redraws) only while the settings screen is open.
func TestMeterDetailOnlyWhileSettingsOpen(t *testing.T) {
	fb := quiet0()
	a := newShotApp(fb)
	layoutOnce := func() {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(420, 900))}
		a.Layout(gtx)
	}
	layoutOnce()
	if fb.detail {
		t.Fatal("detail requested with settings closed")
	}
	a.settings.open = true
	layoutOnce()
	if !fb.detail {
		t.Fatal("detail not requested with settings open")
	}
	a.settings.open = false
	layoutOnce()
	if fb.detail {
		t.Fatal("detail still requested after closing settings")
	}
}

func TestOwnConnectionLine(t *testing.T) {
	self := engine.UserView{Self: true, LinkKnown: true, PingMs: 23, UpLossPct: 0, DownLossPct: 2}
	if got, want := ownConnection(self), "Your connection: 23 ms, upload loss 0%, download loss 2%"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	self.UpLossPct = -1
	if got, want := ownConnection(self), "Your connection: 23 ms, download loss 2%"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	self.DownLossPct, self.PingMs = -1, 0
	if got := ownConnection(self); got != "" {
		t.Fatalf("nothing known, got %q", got)
	}
	host := engine.UserView{Self: true, LinkKnown: false, PingMs: 1, UpLossPct: 0, DownLossPct: 0}
	if got := ownConnection(host); got != "" {
		t.Fatalf("the host's loopback link shows %q", got)
	}
	other := engine.UserView{PingMs: 30, LinkKnown: true}
	if got := ownConnection(other); got != "" {
		t.Fatalf("another user's row shows %q", got)
	}
}
