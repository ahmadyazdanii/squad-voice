package config

import (
	"os"
	"path/filepath"
	"reflect"
	"squadvoice/internal/hotkey"
	"testing"
	"testing/synctest"
	"time"
)

func TestDefaultsWhenMissing(t *testing.T) {
	st := Open(filepath.Join(t.TempDir(), "config.json"))
	s := st.Get()
	if s.Port != 7788 || s.GateThresholdDB != -45 || s.NoiseMode != NoiseAI || !s.Sounds || s.Hotkeys.PTT.Key != 5 {
		t.Fatalf("defaults: %+v", s)
	}
	if st.Note() != "" {
		t.Fatal(st.Note())
	}
}

func TestCorruptKeptAsBak(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte("{not json"), 0o600)
	st := Open(p)
	if st.Note() == "" {
		t.Fatal("expected note")
	}
	if b, err := os.ReadFile(p + ".bak"); err != nil || string(b) != "{not json" {
		t.Fatalf("bak: %v %q", err, b)
	}
	if st.Get().Port != 7788 {
		t.Fatal("defaults expected")
	}
	st.Update(func(s *Settings) { s.Name = "x" })
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := Open(p).Get().Name; got != "x" {
		t.Fatal(got)
	}
}

func TestPartialFileKeepsDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"name":"Ali","port":99999,"masterVolume":7}`), 0o600)
	s := Open(p).Get()
	if s.Name != "Ali" || s.Port != 7788 || s.MasterVolume != 2 || !s.AutoGain {
		t.Fatalf("%+v", s)
	}
}

func TestDebouncedSave(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	synctest.Test(t, func(t *testing.T) {
		st := Open(p)
		for i := 0; i < 5; i++ {
			st.Update(func(s *Settings) { s.InputVolume = float64(i) / 4 })
		}
		time.Sleep(SaveDelay - time.Millisecond)
		synctest.Wait()
		if _, err := os.Stat(p); err == nil {
			t.Fatal("saved before the save delay")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("not saved after the save delay: %v", err)
		}
		if Open(p).Get().InputVolume != 1 {
			t.Fatal("last value must win")
		}
	})
}

func TestUserPrefs(t *testing.T) {
	st := Open("")
	var host [32]byte
	host[0] = 1
	k := UserKey(host, "Sara")
	st.SetUser(k, UserPref{Percent: 150, Muted: true})
	if u := st.Get().User(k); u.Percent != 150 || !u.Muted {
		t.Fatal(u)
	}
	if u := st.Get().User(UserKey([32]byte{}, "Sara")); u.Percent != 100 {
		t.Fatal("other host must not share")
	}
	st.SetUser(k, UserPref{Percent: 100})
	if len(st.Get().Users) != 0 {
		t.Fatal("default must remove the entry")
	}
}

func TestCloseFlushes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	st.Update(func(s *Settings) { s.Name = "Z" })
	st.Close()
	if Open(p).Get().Name != "Z" {
		t.Fatal("close must flush")
	}
}

func TestHotkeyWithoutModifiersSurvivesRestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	st.Update(func(s *Settings) {
		s.Hotkeys.Mute = hotkey.Binding{Key: 'V'} // no modifiers
		s.Hotkeys.PTT = hotkey.Binding{Key: 0x11, Mods: 0}
	})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	got := Open(p).Get().Hotkeys
	if got.Mute != (hotkey.Binding{Key: 'V'}) {
		t.Fatalf("mute binding changed on reload: %+v", got.Mute)
	}
	if got.PTT.Mods != 0 {
		t.Fatalf("ptt: %+v", got.PTT)
	}
}

func TestOldFileWithoutModsLoadsAsNoModifiers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"hotkeys":{"mute":{"key":86}}}`), 0o600)
	got := Open(p).Get().Hotkeys
	if got.Mute != (hotkey.Binding{Key: 86}) {
		t.Fatalf("mute: %+v", got.Mute)
	}
	// An entry that is missing altogether keeps its default.
	if got.Deafen != hotkey.DefaultDeafen || got.PTT != hotkey.DefaultPTT {
		t.Fatalf("defaults lost: %+v", got)
	}
}

func TestFullRoundTripNonDefault(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	st.Update(func(s *Settings) {
		*s = Settings{
			Name: "Zed", InputDevice: "in-1", OutputDevice: "out-2", InputVolume: 1.5, MasterVolume: 0.25,
			GateMode: GatePTT, GateThresholdDB: -33, NoiseMode: NoiseOff, AutoGain: false, Sounds: false,
			KeepInTray: false, TrayHintShown: true, Port: 4242, PublicAddr: "203.0.113.5:4242",
			Hotkeys: Hotkeys{
				PTT:    hotkey.Binding{Key: 0x11},
				Mute:   hotkey.Binding{Key: 'Q', Mods: hotkey.ModAlt},
				Deafen: hotkey.Binding{},
			},
			Users: map[string]UserPref{"a|b": {Percent: 0, Muted: true}, "c|d": {Percent: 175}, "e|f": {Percent: 0}},
		}
	})
	want := st.Get()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	got := Open(p).Get()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip differs:\n got %+v\nwant %+v", got, want)
	}
	if got.NoiseMode != NoiseOff || got.AutoGain || got.Sounds || got.KeepInTray || got.Hotkeys.Deafen.Key != 0 {
		t.Fatal("false values or unset hotkey were replaced by defaults")
	}
}

func TestZeroVolumesSurvive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	st.Update(func(s *Settings) { s.InputVolume, s.MasterVolume = 0, 0 })
	st.Close()
	if s := Open(p).Get(); s.InputVolume != 0 || s.MasterVolume != 0 {
		t.Fatalf("%v %v", s.InputVolume, s.MasterVolume)
	}
}

func TestFailedSaveIsRetriedAndReported(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	os.WriteFile(blocker, []byte("x"), 0o600)
	p := filepath.Join(blocker, "config.json") // parent is a file: every save fails
	synctest.Test(t, func(t *testing.T) {
		after := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
		st := Open(p)
		st.Update(func(s *Settings) { s.Name = "Q" })
		after(SaveDelay) // the first failure is not reported yet
		if e := st.SaveError(); e != "" {
			t.Fatalf("one failed save reported as lasting: %q", e)
		}
		after(time.Second) // the first retry, a second later
		if st.SaveError() == "" {
			t.Fatal("lasting failure not reported")
		}
		// Fix the problem: the next retry must now succeed and clear the error.
		os.Remove(blocker)
		after(2*time.Second - time.Millisecond)
		if st.SaveError() == "" {
			t.Fatal("retried before the backoff was over")
		}
		after(time.Millisecond)
		if st.SaveError() != "" || Open(p).Get().Name != "Q" {
			t.Fatalf("not saved after recovery: %q", st.SaveError())
		}
	})
}

func TestVoiceQualityAndAutoSensitivityDefaults(t *testing.T) {
	d := Default()
	if d.VoiceQuality != QualityMedium || !d.AutoSensitivity {
		t.Fatalf("defaults: %q %v", d.VoiceQuality, d.AutoSensitivity)
	}
	dir := t.TempDir()
	write := func(body string) Settings {
		p := filepath.Join(dir, "c.json")
		os.WriteFile(p, []byte(body), 0o600)
		return Open(p).Get()
	}
	// A file from v1.0.0 has neither key.
	if s := write(`{"name":"Ali","gateThresholdDb":-40}`); s.VoiceQuality != QualityMedium || !s.AutoSensitivity || s.GateThresholdDB != -40 {
		t.Fatalf("old file: %q %v %v", s.VoiceQuality, s.AutoSensitivity, s.GateThresholdDB)
	}
	for in, want := range map[string]string{"low": "low", "high": "high", "medium": "medium", "": "medium", "ultra": "medium", "LOW": "medium"} {
		if s := write(`{"voiceQuality":"` + in + `"}`); s.VoiceQuality != want {
			t.Errorf("voiceQuality %q -> %q, want %q", in, s.VoiceQuality, want)
		}
	}
	if s := write(`{"autoSensitivity":false}`); s.AutoSensitivity {
		t.Error("explicit false was overridden")
	}
	// Updates are normalized too.
	st := Open("")
	st.Update(func(s *Settings) { s.VoiceQuality = "nonsense" })
	if st.Get().VoiceQuality != QualityMedium {
		t.Error("Update kept an unknown quality")
	}
	st.Update(func(s *Settings) { s.VoiceQuality = QualityHigh })
	if st.Get().VoiceQuality != QualityHigh {
		t.Error("Update lost the quality")
	}
}

func TestNoiseModeMigration(t *testing.T) {
	cases := []struct {
		name, json string
		want       NoiseMode
	}{
		{"missing", `{"name":"a"}`, NoiseAI},
		{"old true", `{"noiseSuppression":true}`, NoiseAI},
		{"old false", `{"noiseSuppression":false}`, NoiseOff},
		{"old wrong type", `{"noiseSuppression":"no"}`, NoiseAI},
		{"standard", `{"noiseMode":"standard","noiseSuppression":false}`, NoiseStandard},
		{"off", `{"noiseMode":"off"}`, NoiseOff},
		{"ai beats old false", `{"noiseMode":"ai","noiseSuppression":false}`, NoiseAI},
		{"unknown value", `{"noiseMode":"turbo"}`, NoiseAI},
		{"unknown with old false", `{"noiseMode":"turbo","noiseSuppression":false}`, NoiseOff},
		{"number", `{"noiseMode":3}`, NoiseAI},
		{"null", `{"noiseMode":null}`, NoiseAI},
	}
	for _, c := range cases {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(c.json), 0o600); err != nil {
			t.Fatal(err)
		}
		st := Open(path)
		if got := st.Get().NoiseMode; got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
		if st.Note() != "" {
			t.Errorf("%s: unexpected note %q", c.name, st.Note())
		}
	}
	// A value set at run time that is unknown is replaced.
	st := Open("")
	st.Update(func(s *Settings) { s.NoiseMode = "x" })
	if st.Get().NoiseMode != NoiseAI {
		t.Error("unknown mode not replaced")
	}
}

func TestPortMappingAndRandomPortSettings(t *testing.T) {
	st := Open("")
	g := st.Get()
	if g.PortMapping != "" || g.RandomPort || g.HostOn != "" || g.Port != DefaultPort {
		t.Fatalf("defaults %+v", g)
	}
	st.Update(func(s *Settings) { s.PortMapping, s.HostOn = "maybe", string(make([]byte, 100)) })
	if g := st.Get(); g.PortMapping != "" || g.HostOn != "" {
		t.Fatalf("invalid values kept: %q %q", g.PortMapping, g.HostOn)
	}
	st.Update(func(s *Settings) { s.PortMapping, s.HostOn = PortMappingOn, HostOnPC })
	if g := st.Get(); g.PortMapping != "on" || g.HostOn != "pc" {
		t.Fatal(g)
	}
	for i := 0; i < 50; i++ {
		st.SetRandomPort(false)
		st.SetRandomPort(true)
		if p := st.Get().Port; p < RandomPortMin || p > RandomPortMax {
			t.Fatal(p)
		}
	}
	p := st.Get().Port
	st.SetRandomPort(true)
	if st.Get().Port != p {
		t.Fatal("a random port that is already chosen must stay")
	}
	st.Update(func(s *Settings) { s.Port = 7788 }) // changed by hand
	if st.Get().RandomPort {
		t.Fatal("random flag kept with a hand-set port")
	}
}

func TestMoveHostPrefs(t *testing.T) {
	st := Open("")
	a, b := [32]byte{1}, [32]byte{2}
	st.SetUser(UserKey(a, "Ada"), UserPref{Percent: 150})
	st.SetUser(UserKey(a, "Bo"), UserPref{Percent: 50, Muted: true})
	st.SetUser(UserKey(b, "Bo"), UserPref{Percent: 80}) // already there: kept
	st.SetUser(UserKey([32]byte{3}, "Ada"), UserPref{Percent: 10})
	st.SetShareAudioPref(UserKey(a, "Ada"), UserPref{Percent: 20})
	st.MoveHostPrefs(a, b)
	g := st.Get()
	if g.User(UserKey(b, "Ada")).Percent != 150 || g.User(UserKey(b, "Bo")).Percent != 80 ||
		g.ShareAudioPref(UserKey(b, "Ada")).Percent != 20 || g.User(UserKey([32]byte{3}, "Ada")).Percent != 10 {
		t.Fatalf("%+v", g.Users)
	}
	if _, ok := g.Users[UserKey(a, "Ada")]; ok {
		t.Fatal("old entry kept")
	}
}

func TestEchoModeDefaultsAndValidation(t *testing.T) {
	if got := Default().EchoMode; got != EchoAuto {
		t.Fatalf("default echo mode %q, want auto", got)
	}
	cases := []struct {
		name, json string
		want       EchoMode
	}{
		{"missing (file from before echo cancellation)", `{"noiseMode":"ai"}`, EchoAuto},
		{"auto", `{"echoMode":"auto"}`, EchoAuto},
		{"on", `{"echoMode":"on"}`, EchoOn},
		{"off", `{"echoMode":"off"}`, EchoOff},
		{"unknown value", `{"echoMode":"turbo"}`, EchoAuto},
		{"wrong case", `{"echoMode":"ON"}`, EchoAuto},
		{"number", `{"echoMode":3}`, EchoAuto},
		{"null", `{"echoMode":null}`, EchoAuto},
		{"bool", `{"echoMode":true}`, EchoAuto},
	}
	for _, c := range cases {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(c.json), 0o600); err != nil {
			t.Fatal(err)
		}
		st := Open(p)
		if got := st.Get().EchoMode; got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if st.Note() != "" {
			t.Errorf("%s: unexpected note %q", c.name, st.Note())
		}
	}
	st := Open("")
	st.Update(func(s *Settings) { s.EchoMode = "x" })
	if st.Get().EchoMode != EchoAuto {
		t.Error("unknown mode set at run time not replaced")
	}
}

func TestEchoModeRoundTrip(t *testing.T) {
	for _, m := range []EchoMode{EchoAuto, EchoOn, EchoOff} {
		p := filepath.Join(t.TempDir(), "config.json")
		st := Open(p)
		st.Update(func(s *Settings) { s.EchoMode = m })
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if got := Open(p).Get().EchoMode; got != m {
			t.Errorf("%q came back as %q", m, got)
		}
	}
}

// The room last used is kept next to the place: an older config has none, and a
// nonsense value drops the place too, so that no other room is entered.
func TestHostRoomSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"hostOn":"r1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Open(path)
	if g := st.Get(); g.HostOn != "r1" || g.HostRoom != "" {
		t.Fatalf("old config: %q %q", g.HostOn, g.HostRoom)
	}
	st.Update(func(s *Settings) { s.HostRoom = "00112233445566778899aabbccddeeff" })
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	again := Open(path)
	if g := again.Get(); g.HostOn != "r1" || g.HostRoom != "00112233445566778899aabbccddeeff" {
		t.Fatalf("saved: %q %q", g.HostOn, g.HostRoom)
	}
	again.Update(func(s *Settings) { s.HostRoom = string(make([]byte, 100)) })
	if g := again.Get(); g.HostOn != "" || g.HostRoom != "" {
		t.Fatalf("nonsense: %q %q", g.HostOn, g.HostRoom)
	}
}
