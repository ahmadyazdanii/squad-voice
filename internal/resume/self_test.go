package resume

import (
	"encoding/json"
	"strings"
	"testing"
)

func goodShare() *ShareState {
	return &ShareState{Kind: ShareWindow, HWND: 0x1234, PID: 7, Image: `C:\a\b.exe`, ProcStart: 99, Class: "Cls", Quality: "high", Cursor: true}
}

func goodMonitor() *ShareState {
	return &ShareState{Kind: ShareMonitor, Monitor: 1, Device: `\\.\DISPLAY2`, Rect: [4]int32{-1920, 0, 0, 1080}, Quality: "auto"}
}

func goodMusic() *MusicState {
	return &MusicState{PID: 5, Image: `C:\s\spotify.exe`, ProcStart: 3, Quality: "normal"}
}

func TestSelfStateRoundTrip(t *testing.T) {
	in := SelfState{Muted: true, Deafened: true, Share: goodShare(), Music: goodMusic(), Watching: []string{"Ann", "Bo"}}
	raw, err := in.Encode()
	if err != nil {
		t.Fatal(err)
	}
	out, err := Decode(raw)
	if err != nil || out == nil {
		t.Fatalf("%v %v", out, err)
	}
	if !out.Muted || !out.Deafened || *out.Share != *in.Share || *out.Music != *in.Music || len(out.Watching) != 2 {
		t.Fatalf("%+v", out)
	}
	if out.ShareRejected || out.MusicRejected {
		t.Fatal("good parts rejected")
	}
	mon, _ := SelfState{Share: goodMonitor()}.Encode()
	if o, err := Decode(mon); err != nil || o.Share == nil || o.Share.Device != `\\.\DISPLAY2` {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestDecodeMissingIsNothingToRestore(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("null")} {
		if s, err := Decode(raw); s != nil || err != nil {
			t.Fatalf("%q: %v %v", raw, s, err)
		}
	}
}

func TestDecodeRefusesWhatCannotBeRead(t *testing.T) {
	for name, raw := range map[string]string{
		"not json":      `{`,
		"wrong type":    `[1,2]`,
		"unknown ver":   `{"v":2}`,
		"no version":    `{"muted":true}`,
		"bool as str":   `{"v":1,"muted":"yes"}`,
		"huge":          `{"v":1,"watching":["` + strings.Repeat("a", maxSelfBytes) + `"]}`,
		"pid overflow":  `{"v":1,"music":{"pid":99999999999}}`,
		"rect overflow": `{"v":1,"share":{"kind":"monitor","rect":[0,0,99999999999,1]}}`,
	} {
		if s, err := Decode(json.RawMessage(raw)); err != ErrSelfInvalid || s != nil {
			t.Errorf("%s: %v %v", name, s, err)
		}
	}
}

func TestDecodeDropsInvalidParts(t *testing.T) {
	bad := map[string]func(*ShareState){
		"kind":          func(s *ShareState) { s.Kind = "tab" },
		"no handle":     func(s *ShareState) { s.HWND = 0 },
		"no pid":        func(s *ShareState) { s.PID = 0 },
		"no start":      func(s *ShareState) { s.ProcStart = 0 },
		"no image":      func(s *ShareState) { s.Image = "" },
		"long image":    func(s *ShareState) { s.Image = strings.Repeat("a", maxPathBytes+1) },
		"nul in image":  func(s *ShareState) { s.Image = "a\x00b" },
		"no class":      func(s *ShareState) { s.Class = "" },
		"long class":    func(s *ShareState) { s.Class = strings.Repeat("c", maxClassBytes+1) },
		"bad quality":   func(s *ShareState) { s.Quality = "ultra" },
		"empty quality": func(s *ShareState) { s.Quality = "" },
	}
	for name, f := range bad {
		s := goodShare()
		f(s)
		raw, _ := SelfState{Muted: true, Share: s}.Encode()
		got, err := Decode(raw)
		if err != nil || got.Share != nil || !got.ShareRejected || !got.Muted {
			t.Errorf("window %s: %+v %v", name, got, err)
		}
	}
	badMon := map[string]func(*ShareState){
		"no device":   func(s *ShareState) { s.Device = "" },
		"long device": func(s *ShareState) { s.Device = strings.Repeat("d", maxDeviceBytes+1) },
		"empty rect":  func(s *ShareState) { s.Rect = [4]int32{0, 0, 0, 0} },
		"huge rect":   func(s *ShareState) { s.Rect = [4]int32{0, 0, maxRectAbs + 1, 10} },
		"flipped":     func(s *ShareState) { s.Rect = [4]int32{10, 10, 0, 0} },
	}
	for name, f := range badMon {
		s := goodMonitor()
		f(s)
		raw, _ := SelfState{Share: s}.Encode()
		if got, err := Decode(raw); err != nil || got.Share != nil || !got.ShareRejected {
			t.Errorf("monitor %s: %+v %v", name, got, err)
		}
	}
	badMusic := map[string]func(*MusicState){
		"no pid":   func(m *MusicState) { m.PID = 0 },
		"no start": func(m *MusicState) { m.ProcStart = 0 },
		"no image": func(m *MusicState) { m.Image = "" },
		"long":     func(m *MusicState) { m.Image = strings.Repeat("a", maxPathBytes+1) },
	}
	for name, f := range badMusic {
		m := goodMusic()
		f(m)
		raw, _ := SelfState{Music: m, Share: goodShare()}.Encode()
		got, err := Decode(raw)
		if err != nil || got.Music != nil || !got.MusicRejected || got.Share == nil {
			t.Errorf("music %s: %+v %v", name, got, err)
		}
	}
}

func TestDecodeBoundsTheWatchList(t *testing.T) {
	names := []string{"a", "a", "", strings.Repeat("n", maxNameBytes+1), "bad\x00", "line\nbreak", "b", "c", "d", "e", "f"}
	raw, _ := SelfState{Watching: names}.Encode()
	got, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Watching) != 4 || got.Watching[0] != "a" || got.Watching[1] != "b" || got.Watching[3] != "d" {
		t.Fatalf("%q", got.Watching)
	}
}

// The self member rides in the payload of the guest file and survives it.
func TestGuestStateCarriesSelf(t *testing.T) {
	dir := t.TempDir()
	self, _ := SelfState{Muted: true}.Encode()
	if err := Save(dir, KindGuest, "t", GuestTTL, GuestState{RoomID: "ab", Self: self}); err != nil {
		t.Skip(err)
	}
	var g GuestState
	if err := Load(dir, KindGuest, "t", &g); err != nil {
		t.Fatal(err)
	}
	if s, err := Decode(g.Self); err != nil || !s.Muted || g.RoomID != "ab" {
		t.Fatalf("%+v %v", s, err)
	}
	// An old file has no self member.
	if err := Save(dir, KindGuest, "t", GuestTTL, struct {
		RoomID string `json:"roomId"`
	}{"cd"}); err != nil {
		t.Fatal(err)
	}
	g = GuestState{}
	if err := Load(dir, KindGuest, "t", &g); err != nil || g.Self != nil {
		t.Fatalf("%+v %v", g, err)
	}
}
