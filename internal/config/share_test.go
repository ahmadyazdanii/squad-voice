package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"squadvoice/internal/hotkey"
)

func TestShareDefaults(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "config.json")).Get()
	if s.ShareQuality != ShareAuto || !s.ShareCursor || s.SharePolicy != PolicyEveryone || s.ShareUploadLimitKbps != 0 {
		t.Fatalf("share defaults: %+v", s)
	}
	if !s.Hotkeys.Share.IsZero() {
		t.Fatalf("share hotkey must be unbound by default: %+v", s.Hotkeys.Share)
	}
	if d := Default(); d.ShareQuality != ShareAuto || !d.ShareCursor {
		t.Fatalf("Default(): %+v", d)
	}
}

func TestShareHideAppDefaultRoundTripAndOldFiles(t *testing.T) {
	if !Default().ShareHideApp {
		t.Fatal("Default(): shareHideApp must be on")
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if !Open(p).Get().ShareHideApp {
		t.Fatal("new install: shareHideApp must be on")
	}
	// A file from before the option existed gets the default (on).
	os.WriteFile(p, []byte(`{"name":"Old","shareCursor":false}`), 0o600)
	if !Open(p).Get().ShareHideApp {
		t.Fatal("old file: shareHideApp must default to on")
	}
	// Off survives a save and a reload, and so does on afterwards.
	st := Open(p)
	st.Update(func(s *Settings) { s.ShareHideApp = false })
	if st.Get().ShareHideApp {
		t.Fatal("update lost")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(p)
	if !strings.Contains(string(body), `"shareHideApp": false`) && !strings.Contains(string(body), `"shareHideApp":false`) {
		t.Fatalf("not written as shareHideApp=false: %s", body)
	}
	st = Open(p)
	if st.Get().ShareHideApp {
		t.Fatal("explicit shareHideApp=false replaced by the default")
	}
	st.Update(func(s *Settings) { s.ShareHideApp = true })
	st.Close()
	if !Open(p).Get().ShareHideApp {
		t.Fatal("on did not round trip")
	}
	// A wrong type is a damaged file like for any other field, never a crash,
	// and the defaults are used.
	os.WriteFile(p, []byte(`{"shareHideApp":"no"}`), 0o600)
	if st := Open(p); !st.Get().ShareHideApp {
		t.Fatalf("damaged file: defaults expected, got off (note %q)", st.Note())
	}
}

func TestShareRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	st.Update(func(s *Settings) {
		s.ShareQuality, s.ShareCursor, s.SharePolicy, s.ShareUploadLimitKbps = ShareHigh, false, PolicyHost, 6000
		s.ShareHideApp = false
		s.Hotkeys.Share = hotkey.Binding{Key: 'S', Mods: hotkey.ModCtrl | hotkey.ModAlt}
	})
	want := st.Get()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	got := Open(p).Get()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip differs:\n got %+v\nwant %+v", got, want)
	}
	if got.ShareQuality != ShareHigh || got.ShareCursor || got.ShareHideApp || got.SharePolicy != PolicyHost || got.ShareUploadLimitKbps != 6000 ||
		got.Hotkeys.Share != (hotkey.Binding{Key: 'S', Mods: hotkey.ModCtrl | hotkey.ModAlt}) {
		t.Fatalf("share settings lost: %+v", got)
	}
}

func TestShareValuesClamp(t *testing.T) {
	st := Open("")
	st.Update(func(s *Settings) {
		s.ShareQuality, s.SharePolicy, s.ShareUploadLimitKbps = "ultra", "everybody", 1234
	})
	s := st.Get()
	if s.ShareQuality != ShareAuto || s.SharePolicy != PolicyEveryone || s.ShareUploadLimitKbps != 0 {
		t.Fatalf("not clamped: %+v", s)
	}
	for _, kbps := range ShareUploadLimits {
		st.Update(func(s *Settings) { s.ShareUploadLimitKbps = kbps })
		if got := st.Get().ShareUploadLimitKbps; got != kbps {
			t.Fatalf("allowed limit %d became %d", kbps, got)
		}
	}
	for _, kbps := range []int{-5, 1, 2999, 3001, 20001, 1 << 30} {
		st.Update(func(s *Settings) { s.ShareUploadLimitKbps = kbps })
		if got := st.Get().ShareUploadLimitKbps; got != 0 {
			t.Fatalf("limit %d became %d, want 0", kbps, got)
		}
	}
}

func TestShareUnknownValuesInFileClamp(t *testing.T) {
	for name, body := range map[string]string{
		"unknown strings": `{"shareQuality":"max","sharePolicy":"admins","shareUploadLimitKbps":7}`,
		"wrong types":     `{"shareQuality":3,"sharePolicy":{"a":1}}`,
		"empty strings":   `{"shareQuality":"","sharePolicy":""}`,
	} {
		p := filepath.Join(t.TempDir(), "config.json")
		os.WriteFile(p, []byte(body), 0o600)
		st := Open(p)
		s := st.Get()
		if st.Note() != "" {
			t.Fatalf("%s: file treated as damaged: %s", name, st.Note())
		}
		if s.ShareQuality != ShareAuto || s.SharePolicy != PolicyEveryone || s.ShareUploadLimitKbps != 0 {
			t.Fatalf("%s: %+v", name, s)
		}
	}
}

func TestOldFileWithoutShareFieldsLoads(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	old := `{"name":"Old","inputVolume":1,"masterVolume":1,"gateMode":"voice","gateThresholdDb":-45,
	"autoSensitivity":true,"voiceQuality":"high","noiseMode":"ai","autoGain":true,"sounds":true,"keepInTray":true,
	"port":7788,"hotkeys":{"ptt":{"key":5,"mods":0},"mute":{"key":77,"mods":3},"deafen":{"key":68,"mods":3}}}`
	os.WriteFile(p, []byte(old), 0o600)
	st := Open(p)
	if st.Note() != "" {
		t.Fatal(st.Note())
	}
	s := st.Get()
	if s.Name != "Old" || s.VoiceQuality != QualityHigh || s.Hotkeys.Mute.Key != 77 {
		t.Fatalf("old settings lost: %+v", s)
	}
	if s.ShareQuality != ShareAuto || !s.ShareCursor || s.SharePolicy != PolicyEveryone || s.ShareUploadLimitKbps != 0 || !s.Hotkeys.Share.IsZero() {
		t.Fatalf("share defaults missing: %+v", s)
	}
	// An explicit false stays false (the default is true).
	os.WriteFile(p, []byte(`{"shareCursor":false}`), 0o600)
	if Open(p).Get().ShareCursor {
		t.Fatal("explicit shareCursor=false replaced by the default")
	}
}

func TestClearedShareHotkeyStaysCleared(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	st.Update(func(s *Settings) { s.Hotkeys.Share = hotkey.Binding{Key: 'P'} })
	st.Close()
	st = Open(p)
	if st.Get().Hotkeys.Share.Key != 'P' {
		t.Fatal("binding not saved")
	}
	st.Update(func(s *Settings) { s.Hotkeys.Share = hotkey.Binding{} }) // the user cleared it
	st.Close()
	if got := Open(p).Get().Hotkeys.Share; !got.IsZero() {
		t.Fatalf("cleared share hotkey came back: %+v", got)
	}
	// ... and clearing the other bindings does not bring any default back
	// either, while the share binding set earlier survives their edits.
	st = Open(p)
	st.Update(func(s *Settings) {
		s.Hotkeys.Share = hotkey.Binding{Key: 'K', Mods: hotkey.ModShift}
		s.Hotkeys.Mute, s.Hotkeys.Deafen = hotkey.Binding{}, hotkey.Binding{}
	})
	st.Close()
	got := Open(p).Get().Hotkeys
	if got.Share != (hotkey.Binding{Key: 'K', Mods: hotkey.ModShift}) || !got.Mute.IsZero() || !got.Deafen.IsZero() {
		t.Fatalf("hotkeys %+v", got)
	}
	// A file that never mentions the share hotkey keeps it unbound.
	os.WriteFile(p, []byte(`{"hotkeys":{"ptt":{"key":5,"mods":0}}}`), 0o600)
	if !Open(p).Get().Hotkeys.Share.IsZero() {
		t.Fatal("absent share hotkey got a value")
	}
}

func TestShareAudioDefaultAndRoundTrip(t *testing.T) {
	if Default().ShareAudio {
		t.Fatal("Default(): shareAudio must be off")
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if Open(p).Get().ShareAudio {
		t.Fatal("new install: shareAudio must be off")
	}
	// A file from before the option existed gets the default (off).
	os.WriteFile(p, []byte(`{"name":"Old","shareCursor":false}`), 0o600)
	if Open(p).Get().ShareAudio {
		t.Fatal("old file: shareAudio must default to off")
	}
	st := Open(p)
	st.Update(func(s *Settings) { s.ShareAudio = true })
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(p)
	if !strings.Contains(string(body), `"shareAudio": true`) {
		t.Fatalf("not written as shareAudio=true: %s", body)
	}
	if !Open(p).Get().ShareAudio {
		t.Fatal("on did not round trip")
	}
	os.WriteFile(p, []byte(`{"shareAudio":"yes"}`), 0o600)
	if st := Open(p); st.Get().ShareAudio {
		t.Fatalf("damaged file: defaults expected (note %q)", st.Note())
	}
}

func TestShareAudioPrefsPerSharer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	st := Open(p)
	var hk [32]byte
	hk[0] = 7
	ka, kb := UserKey(hk, "Sara"), UserKey(hk, "Nima")
	if got := st.Get().ShareAudioPref(ka); got.Percent != 100 || got.Muted {
		t.Fatalf("default %+v", got)
	}
	st.SetShareAudioPref(ka, UserPref{Percent: 150})
	st.SetShareAudioPref(kb, UserPref{Percent: 100, Muted: true})
	// Independent of the voice preference of the same user.
	st.SetUser(ka, UserPref{Percent: 30})
	s := st.Get()
	if s.ShareAudioPref(ka).Percent != 150 || !s.ShareAudioPref(kb).Muted || s.User(ka).Percent != 30 {
		t.Fatalf("%+v / %+v", s.ShareAudioUsers, s.Users)
	}
	// Out of range values are clamped; defaults remove the entry.
	st.SetShareAudioPref(ka, UserPref{Percent: 900})
	if got := st.Get().ShareAudioPref(ka).Percent; got != 200 {
		t.Fatalf("clamped to %d", got)
	}
	st.SetShareAudioPref(kb, UserPref{Percent: 100})
	if _, ok := st.Get().ShareAudioUsers[kb]; ok {
		t.Fatal("a default preference is stored")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	s = Open(p).Get()
	if s.ShareAudioPref(ka).Percent != 200 || s.User(ka).Percent != 30 {
		t.Fatalf("not persisted: %+v", s.ShareAudioUsers)
	}
	// The copy handed out is independent of the store.
	s.ShareAudioUsers[ka] = UserPref{Percent: 1}
	st2 := Open(p)
	if st2.Get().ShareAudioPref(ka).Percent != 200 {
		t.Fatal("Get exposes the internal map")
	}
}
