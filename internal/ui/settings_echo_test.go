package ui

import (
	"gioui.org/widget"
	"testing"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

func TestEchoNote(t *testing.T) {
	cases := []struct {
		mode   config.EchoMode
		status string
		want   string
	}{
		{config.EchoOff, "Active (speakers)", "Off"}, // the click is answered at once
		{config.EchoOn, "Off (headphones)", "Active"},
		{config.EchoAuto, "Active (speakers)", "Active (speakers)"},
		{config.EchoAuto, "Off (headphones)", "Off (headphones)"},
		{config.EchoAuto, "Off (headset)", "Off (headset)"},
		{config.EchoAuto, "Active", "Active"},
		{config.EchoAuto, "", "Off"},
	}
	for _, c := range cases {
		if got := echoNote(engine.Snapshot{EchoStatus: c.status}, c.mode); got != c.want {
			t.Errorf("mode %q status %q: %q, want %q", c.mode, c.status, got, c.want)
		}
	}
}

func TestEchoButtonsChangeTheSetting(t *testing.T) {
	a := newShotApp(quiet0())
	f := &settingsFrames{t: t, a: a}
	st := &a.settings
	a.openSettings()
	st.page = pageMic
	f.frame()
	if got := a.cfg.Get().EchoMode; got != config.EchoAuto {
		t.Fatalf("default %q, want auto", got)
	}
	for _, c := range []struct {
		btn  *widget.Clickable
		want config.EchoMode
	}{
		{&st.ecOn, config.EchoOn}, {&st.ecOff, config.EchoOff}, {&st.ecAuto, config.EchoAuto}, {&st.ecOff, config.EchoOff},
	} {
		c.btn.Click()
		f.frame()
		if got := a.cfg.Get().EchoMode; got != c.want {
			t.Fatalf("after the click the setting is %q, want %q", got, c.want)
		}
	}
	// The noise setting is untouched by all that.
	if a.cfg.Get().NoiseMode != config.NoiseAI {
		t.Error("noise mode changed")
	}
}

func TestEchoRowIsOnTheMicPageAndFound(t *testing.T) {
	res := searchSettings("echo cancellation")
	if len(res) == 0 || res[0].key != "mic.echo" {
		t.Fatalf("results %v", res)
	}
	for _, q := range []string{"echo", "speakers", "feedback"} {
		found := false
		for _, e := range searchSettings(q) {
			found = found || e.key == "mic.echo"
		}
		if !found {
			t.Errorf("%q does not find the echo setting", q)
		}
	}
	a := settingsApp(pageMic, func(s *engine.Snapshot) { s.EchoStatus = "Active (speakers)" }, nil)
	d := pageCtx{snap: a.be.Snapshot(), s: a.cfg.Get(), devIn: a.devCap, devOut: a.devRen}
	row := false
	for _, it := range a.pageItems(pageMic, d) {
		for _, k := range it.keys {
			row = row || k == "mic.echo"
		}
	}
	if !row {
		t.Error("no echo row on the Microphone page")
	}
}

func TestEchoNoteShowsTheCancellersFigures(t *testing.T) {
	d := engine.EchoDiagView{Active: true, Locked: true, DelayMs: 62.6, ReductionDB: 24.2, RefDB: -23, RefReady: true}
	got := echoNote(engine.Snapshot{EchoStatus: "Active (speakers)", EchoDiag: d}, config.EchoAuto)
	want := "Active (speakers)\nEcho reduced by 24 dB · delay 63 ms · reference -23 dB"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	d.Locked, d.ReductionDB, d.RefReady, d.Underruns = false, 0, false, 3
	got = echoNote(engine.Snapshot{EchoStatus: "Active (speakers)", EchoDiag: d}, config.EchoAuto)
	want = "Active (speakers)\nNo echo heard yet · delay not found · no reference · 3 reference gaps"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// Nothing is added when it is off, on headphones, or the canceller has not reported.
	if got := echoNote(engine.Snapshot{EchoStatus: "Off (headphones)", EchoDiag: d}, config.EchoAuto); got != "Off (headphones)" {
		t.Errorf("headphones: %q", got)
	}
	if got := echoNote(engine.Snapshot{EchoStatus: "Active (speakers)"}, config.EchoAuto); got != "Active (speakers)" {
		t.Errorf("no figures yet: %q", got)
	}
	if got := echoNote(engine.Snapshot{EchoDiag: d}, config.EchoOff); got != "Off" {
		t.Errorf("off: %q", got)
	}
}
