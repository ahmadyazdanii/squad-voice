package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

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

func TestFormatters(t *testing.T) {
	for n, want := range map[uint64]string{0: "less than 0.1 MB", 49_999: "less than 0.1 MB", 160_000: "0.2 MB", 2_500_000_000: "2.50 GB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
	if got := formatBytesShort(10); got != "< 0.1 MB" {
		t.Errorf("short: %q", got)
	}
	for kbps, want := range map[float64]string{0: "0 kbit/s", 51.2: "51 kbit/s", 999.4: "999 kbit/s", 999.6: "1.0 Mbit/s", 2840: "2.8 Mbit/s", 12500: "12.5 Mbit/s", -3: "0 kbit/s"} {
		if got := formatRate(kbps); got != want {
			t.Errorf("formatRate(%v) = %q, want %q", kbps, got, want)
		}
	}
}

// The table shows voice, screen share, music and total; the screen share and
// music rows are dimmed until something moved.
func TestDataRows(t *testing.T) {
	d := engine.DataView{UpKbps: 3000, DownKbps: 250, UpBytes: 40_000_000, DownBytes: 2_000_000,
		VideoUpKbps: 2900, VideoUpBytes: 38_000_000, VoiceUpKbps: 100, VoiceDownKbps: 250, VoiceUpBytes: 2_000_000, VoiceDownBytes: 2_000_000}
	rows := dataRows(d)
	if len(rows) != 4 || rows[0].name != "Voice" || rows[1].name != "Screen share" || rows[2].name != "Music" || rows[3].name != "Total" {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].upKbps != 100 || rows[1].upKbps != 2900 || rows[3].upKbps != 3000 || rows[1].upB != 38_000_000 {
		t.Errorf("figures %+v", rows)
	}
	if rows[1].dimmed || !rows[2].dimmed || !rows[3].emphasis {
		t.Errorf("flags %+v", rows)
	}
	if !dataRows(engine.DataView{UpBytes: 5})[1].dimmed {
		t.Error("screen share row not dimmed without video")
	}
	d.MusicDownBytes, d.MusicDownKbps = 4_000_000, 96
	if r := dataRows(d)[2]; r.dimmed || r.downKbps != 96 || r.downB != 4_000_000 {
		t.Errorf("music row %+v", r)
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
	// Only the pages with live numbers ask: General (data), Audio (mic test)
	// and Voice (level meter), not Screen, Music, Shortcuts or Hosting.
	for tab := settingsTab(0); tab < numSettingsTabs; tab++ {
		a.settings.tab = tab
		layoutOnce()
		if fb.detail != tab.meterPage() {
			t.Errorf("tab %v: detail = %v", settingsTabInfo[tab].name, fb.detail)
		}
	}
	if tabScreen.meterPage() || tabMusic.meterPage() || tabShortcuts.meterPage() || tabHosting.meterPage() || !tabGeneral.meterPage() || !tabVoice.meterPage() {
		t.Error("meterPage")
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
