package resume

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// SelfState is the user's own call state that has to survive an update
// restart: mute and deafen, the screen share, the music they play and the
// shares they watch. It is carried in the payload of both kinds of resume file
// (as the "self" member) and is handled like any untrusted input when it is
// read back: Decode bounds every field and drops what is not valid.
type SelfState struct {
	Version int `json:"v"`
	// Muted and Deafened are the two switches as the user set them (not the
	// effective mute, which deafening implies).
	Muted    bool `json:"muted"`
	Deafened bool `json:"deafened"`
	// Share is set only while this user shares the screen.
	Share *ShareState `json:"share,omitempty"`
	// Music is set only while this user plays an app's sound to the room.
	Music *MusicState `json:"music,omitempty"`
	// Watching lists the people whose share this user watches. The client
	// does not learn other members' public keys, only their names (unique in
	// a room), which is also what the per-user settings are keyed by.
	Watching []string `json:"watching,omitempty"`

	// ShareLost and MusicLost: the share or the music was running but could
	// not be described well enough to be recognised again, so the new process
	// can only tell the user it stopped.
	ShareLost bool `json:"shareLost,omitempty"`
	MusicLost bool `json:"musicLost,omitempty"`

	// Not stored: set by Decode when a stored part was rejected.
	ShareRejected bool `json:"-"`
	MusicRejected bool `json:"-"`
}

// SelfVersion is the version Encode writes.
const SelfVersion = 1

// Kinds of shared source.
const (
	ShareWindow  = "window"
	ShareMonitor = "monitor"
)

// ShareState describes a running share well enough to prove later that a
// source is the same one.
type ShareState struct {
	Kind string `json:"kind"` // ShareWindow or ShareMonitor

	// Window: handle, owning process id, program path, process creation time
	// (see screen.ProcessIdentity) and window class.
	HWND      uint64 `json:"hwnd,omitempty"`
	PID       uint32 `json:"pid,omitempty"`
	Image     string `json:"image,omitempty"`
	ProcStart uint64 `json:"procStart,omitempty"`
	Class     string `json:"class,omitempty"`

	// Monitor: handle, display device name and desktop rectangle.
	Monitor uint64   `json:"monitor,omitempty"`
	Device  string   `json:"device,omitempty"`
	Rect    [4]int32 `json:"rect,omitempty"`

	// Options of the running share.
	Quality string `json:"quality"` // auto, low, medium, high
	Cursor  bool   `json:"cursor"`
	Paused  bool   `json:"paused,omitempty"`
	// Sound and HideApp are the settings in force; they live in the settings
	// file, so they come back by themselves.
	Sound   bool `json:"sound,omitempty"`
	HideApp bool `json:"hideApp,omitempty"`
}

// MusicState describes the app whose sound this user plays.
type MusicState struct {
	PID       uint32 `json:"pid"`
	Image     string `json:"image"`
	ProcStart uint64 `json:"procStart"`
	Quality   string `json:"quality"` // as in the settings
}

// Bounds applied to everything read from the file.
const (
	maxSelfBytes   = 16 << 10
	maxWatching    = 4
	maxNameBytes   = 64
	maxPathBytes   = 4096
	maxClassBytes  = 256
	maxDeviceBytes = 64
	maxRectAbs     = 1 << 20
)

// ErrSelfInvalid is returned by Decode for a self state that cannot be read at
// all. The caller keeps the user muted then.
var ErrSelfInvalid = errors.New("resume: self state is invalid")

// Encode returns the member to store in a payload.
func (s SelfState) Encode() (json.RawMessage, error) {
	s.Version = SelfVersion
	return json.Marshal(s)
}

// Decode reads the self member of a payload. A missing member gives (nil, nil):
// nothing to restore. A member that is present but unreadable (bad JSON, too
// large, a newer version) gives ErrSelfInvalid. Parts that are readable but
// not valid are removed and flagged in ShareRejected and MusicRejected.
func Decode(raw json.RawMessage) (*SelfState, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if len(raw) > maxSelfBytes {
		return nil, ErrSelfInvalid
	}
	var s SelfState
	if json.Unmarshal(raw, &s) != nil || s.Version != SelfVersion {
		return nil, ErrSelfInvalid
	}
	s.ShareRejected, s.MusicRejected = false, false
	if s.Share != nil && !s.Share.valid() {
		s.Share, s.ShareRejected = nil, true
	}
	if s.Music != nil && !s.Music.valid() {
		s.Music, s.MusicRejected = nil, true
	}
	s.Watching = cleanNames(s.Watching)
	return &s, nil
}

func cleanNames(in []string) []string {
	var out []string
	for _, n := range in {
		if len(out) >= maxWatching {
			break
		}
		if n == "" || len(n) > maxNameBytes || !utf8.ValidString(n) || hasControl(n) {
			continue
		}
		dup := false
		for _, o := range out {
			dup = dup || o == n
		}
		if !dup {
			out = append(out, n)
		}
	}
	return out
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func okText(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func okQuality(q string) bool {
	switch q {
	case "auto", "low", "medium", "high":
		return true
	}
	return false
}

func okRect(r [4]int32) bool {
	for _, v := range r {
		if v < -maxRectAbs || v > maxRectAbs {
			return false
		}
	}
	return r[2] > r[0] && r[3] > r[1]
}

func (s *ShareState) valid() bool {
	if !okQuality(s.Quality) {
		return false
	}
	switch s.Kind {
	case ShareWindow:
		return s.HWND != 0 && s.PID != 0 && s.ProcStart != 0 &&
			s.Image != "" && okText(s.Image, maxPathBytes) &&
			s.Class != "" && okText(s.Class, maxClassBytes)
	case ShareMonitor:
		return s.Device != "" && okText(s.Device, maxDeviceBytes) && okRect(s.Rect)
	}
	return false
}

func (m *MusicState) valid() bool {
	return m.PID != 0 && m.ProcStart != 0 && m.Image != "" && okText(m.Image, maxPathBytes) &&
		(m.Quality == "" || okText(m.Quality, 32))
}
