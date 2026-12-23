// Package config stores the user's settings in config.json.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/hotkey"
)

// Gate modes as stored in the file.
const (
	GateVoice = "voice"
	GatePTT   = "ptt"
)

// NoiseMode is the noise suppression setting as stored in the file. Any JSON
// value is accepted when reading; what is not a known mode reads as empty and
// is replaced by a default (see Open and clamp).
type NoiseMode string

// Noise suppression modes.
const (
	NoiseOff      NoiseMode = "off"
	NoiseStandard NoiseMode = "standard"
	NoiseAI       NoiseMode = "ai"
)

// UnmarshalJSON never fails: a value that is not a string reads as "".
func (m *NoiseMode) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = ""
	}
	*m = NoiseMode(s)
	return nil
}

func (m NoiseMode) valid() bool { return m == NoiseOff || m == NoiseStandard || m == NoiseAI }

// EchoMode is the echo cancellation setting as stored in the file. Like
// NoiseMode it never fails to decode: what is not a known value reads as ""
// and clamp replaces it by EchoAuto.
type EchoMode string

// Echo cancellation modes. In auto the canceller runs only while the output
// device is not headphones or a headset.
const (
	EchoAuto EchoMode = "auto"
	EchoOn   EchoMode = "on"
	EchoOff  EchoMode = "off"
)

// UnmarshalJSON never fails: a value that is not a string reads as "".
func (m *EchoMode) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = ""
	}
	*m = EchoMode(s)
	return nil
}

func (m EchoMode) valid() bool { return m == EchoAuto || m == EchoOn || m == EchoOff }

// Voice quality levels as stored in the file.
const (
	QualityLow    = "low"
	QualityMedium = "medium"
	QualityHigh   = "high"
)

// ShareQuality is the screen-share quality preset as stored in the file. Like
// NoiseMode it never fails to decode: what is not a known value reads as ""
// and clamp replaces it by the default.
type ShareQuality string

// Screen-share quality presets.
const (
	ShareAuto   ShareQuality = "auto"
	ShareLow    ShareQuality = "low"
	ShareMedium ShareQuality = "medium"
	ShareHigh   ShareQuality = "high"
)

// UnmarshalJSON never fails: a value that is not a string reads as "".
func (q *ShareQuality) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = ""
	}
	*q = ShareQuality(s)
	return nil
}

func (q ShareQuality) valid() bool {
	return q == ShareAuto || q == ShareLow || q == ShareMedium || q == ShareHigh
}

// SharePolicy says who may share their screen in a room this user hosts, as
// stored in the file. Unknown values read as "" and clamp to everyone.
type SharePolicy string

// Share policies.
const (
	PolicyEveryone SharePolicy = "everyone"
	PolicyHost     SharePolicy = "host"
	PolicyNobody   SharePolicy = "nobody"
)

// UnmarshalJSON never fails: a value that is not a string reads as "".
func (p *SharePolicy) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = ""
	}
	*p = SharePolicy(s)
	return nil
}

func (p SharePolicy) valid() bool { return p == PolicyEveryone || p == PolicyHost || p == PolicyNobody }

// ShareUploadLimits are the allowed values of ShareUploadLimitKbps (0 = auto).
var ShareUploadLimits = []int{0, 3000, 6000, 10000, 20000}

// DefaultPort is the UDP port used when hosting.
const DefaultPort = 7788

// Port mapping permissions as stored in the file.
const (
	PortMappingOn  = "on"
	PortMappingOff = "off"
)

// The range a random port is chosen from.
const (
	RandomPortMin = 20000
	RandomPortMax = 59999
)

// HostOnPC is the HostOn value for hosting on this PC.
const HostOnPC = "pc"

// maxHostOn bounds the stored place.
const maxHostOn = 64

// SaveDelay is how long changes are batched before they are written.
const SaveDelay = 500 * time.Millisecond

// UserPref is the local playback preference for one remote user.
type UserPref struct {
	// Percent is the playback volume, 0 to 200 (100 = unchanged).
	Percent int  `json:"percent"`
	Muted   bool `json:"muted,omitempty"`
}

// Hotkeys are the bindings. Share is unbound by default; every binding is
// written in full (no omitempty), so one the user cleared stays cleared.
type Hotkeys struct {
	PTT    hotkey.Binding `json:"ptt"`
	Mute   hotkey.Binding `json:"mute"`
	Deafen hotkey.Binding `json:"deafen"`
	Share  hotkey.Binding `json:"share"`
}

// Settings is the content of config.json.
type Settings struct {
	Name         string  `json:"name"`
	InputDevice  string  `json:"inputDevice"`  // "" = system default
	OutputDevice string  `json:"outputDevice"` // "" = system default
	InputVolume  float64 `json:"inputVolume"`  // linear, 0 to 2
	MasterVolume float64 `json:"masterVolume"` // linear, 0 to 2

	GateMode        string  `json:"gateMode"`
	GateThresholdDB float64 `json:"gateThresholdDb"`
	// AutoSensitivity makes the voice-activation threshold follow the noise
	// floor; GateThresholdDB then applies only when it is off.
	AutoSensitivity bool `json:"autoSensitivity"`

	// VoiceQuality is "low", "medium" or "high": what this user sends.
	VoiceQuality string `json:"voiceQuality"`

	// NoiseMode is "off", "standard" or "ai". Files from before it existed have
	// the boolean noiseSuppression instead (see Open).
	NoiseMode NoiseMode `json:"noiseMode"`
	// EchoMode is "auto" (default; cancel echo unless the output is headphones
	// or a headset), "on" or "off". Files from before it existed read as auto.
	EchoMode EchoMode `json:"echoMode"`
	AutoGain bool     `json:"autoGain"`
	Sounds   bool     `json:"sounds"`

	// KeepInTray keeps the app running in the notification area when the window
	// is closed. TrayHintShown records that the one-time balloon was shown.
	KeepInTray    bool `json:"keepInTray"`
	TrayHintShown bool `json:"trayHintShown"`
	// RelayLeaveHintShown records that the one-time note "the room stays open
	// for remembered friends" was shown when the owner left a relay room.
	RelayLeaveHintShown bool `json:"relayLeaveHintShown"`

	// AutoUpdate lets the app check GitHub for a new version by itself (every
	// few hours). Nothing is ever installed without the user choosing it.
	AutoUpdate bool `json:"autoUpdate"`

	Port       int    `json:"port"`
	PublicAddr string `json:"publicAddr"` // manual "ip:port", optional

	// PortMapping is the permission to ask the router to open the port (PCP,
	// NAT-PMP, UPnP): "" (not asked yet), "on" or "off". Nothing is sent to the
	// router unless it is "on". RandomPort says Port was chosen at random
	// (from RandomPortMin to RandomPortMax) instead of the default.
	PortMapping string `json:"portMapping"`
	RandomPort  bool   `json:"randomPort"`
	// HostOn is the last choice of where to host: "" (not chosen yet), "pc", or
	// the ID of a saved relay.
	HostOn string `json:"hostOn"`
	// HostRoom is the room of the relay in HostOn that was used last, as 32 hex
	// digits; empty is its first room. A field of its own, so that an older
	// version still reads HostOn.
	HostRoom string `json:"hostRoom,omitempty"`

	Hotkeys Hotkeys `json:"hotkeys"`

	// ShareQuality is the screen-share preset, ShareCursor whether the mouse
	// cursor is part of the picture and ShareHideApp whether our own windows
	// are kept out of a share of a whole screen (and out of nothing else; they
	// can be screenshotted normally otherwise). SharePolicy and ShareUploadLimitKbps are
	// host settings: who may share, and the cap on the video the host relays
	// (0 = automatic). The chosen source is never stored.
	ShareQuality ShareQuality `json:"shareQuality"`
	ShareCursor  bool         `json:"shareCursor"`
	ShareHideApp bool         `json:"shareHideApp"`
	// ShareAudio: a share you start carries sound (the window's own sound for a
	// window, the computer's sound without SquadVoice for a screen). Chosen
	// before sharing; off by default.
	ShareAudio           bool        `json:"shareAudio"`
	SharePolicy          SharePolicy `json:"sharePolicy"`
	ShareUploadLimitKbps int         `json:"shareUploadLimitKbps"`

	// MusicQuality is the rate of the music you play, MusicPolicy (a host
	// setting) says who may play music, and MusicDucking lowers the music while
	// people talk. The volume and mute of the Music player are kept per host in Users.
	MusicQuality MusicQuality `json:"musicQuality"`
	MusicPolicy  SharePolicy  `json:"musicPolicy"`
	MusicDucking bool         `json:"musicDucking"`

	// Users holds per-user playback preferences keyed by UserKey.
	Users map[string]UserPref `json:"users,omitempty"`
	// ShareAudioUsers holds the playback volume and mute of the sound of each
	// sharer, keyed like Users (the same user can be at another volume as a
	// sharer than as a voice).
	ShareAudioUsers map[string]UserPref `json:"shareAudioUsers,omitempty"`
}

// Default returns the default settings.
func Default() Settings {
	return Settings{
		InputVolume: 1, MasterVolume: 1,
		GateMode: GateVoice, GateThresholdDB: -45, AutoSensitivity: true, VoiceQuality: QualityMedium,
		NoiseMode: NoiseAI, EchoMode: EchoAuto, AutoGain: true, Sounds: true, KeepInTray: true, AutoUpdate: true,
		Port:         DefaultPort,
		ShareQuality: ShareAuto, ShareCursor: true, ShareHideApp: true, SharePolicy: PolicyEveryone,
		MusicQuality: MusicNormal, MusicPolicy: PolicyEveryone, MusicDucking: true,
		Hotkeys: Hotkeys{
			PTT: hotkey.DefaultPTT, Mute: hotkey.DefaultMute, Deafen: hotkey.DefaultDeafen,
		},
	}
}

// UserKey is the key of a remote user's preference: the host key and the
// user's name, so the same name on another host does not share settings.
func UserKey(hostKey [32]byte, name string) string {
	return hex.EncodeToString(hostKey[:]) + "|" + name
}

// maxUsers bounds the per-user table so it cannot grow without limit.
const maxUsers = 512

// clampPrefs limits the percentages of a preference table to 0..200 and drops
// the entries that say what the default says.
func clampPrefs(m map[string]UserPref) {
	for k, u := range m {
		u.Percent = min(max(u.Percent, 0), 200)
		if u.Percent == 100 && !u.Muted {
			delete(m, k)
			continue
		}
		m[k] = u
	}
}

func (s *Settings) clamp() {
	clampF := func(v *float64, lo, hi, def float64) {
		if math.IsNaN(*v) || math.IsInf(*v, 0) {
			*v = def
		}
		*v = math.Min(hi, math.Max(lo, *v))
	}
	clampF(&s.InputVolume, 0, 2, 1)
	clampF(&s.MasterVolume, 0, 2, 1)
	clampF(&s.GateThresholdDB, -80, -10, -45)
	if !s.NoiseMode.valid() {
		s.NoiseMode = NoiseAI
	}
	if !s.EchoMode.valid() {
		s.EchoMode = EchoAuto
	}
	if s.GateMode != GatePTT {
		s.GateMode = GateVoice
	}
	switch s.VoiceQuality {
	case QualityLow, QualityHigh:
	default:
		s.VoiceQuality = QualityMedium
	}
	if !s.ShareQuality.valid() {
		s.ShareQuality = ShareAuto
	}
	if !s.SharePolicy.valid() {
		s.SharePolicy = PolicyEveryone
	}
	if !s.MusicQuality.valid() {
		s.MusicQuality = MusicNormal
	}
	if !s.MusicPolicy.valid() {
		s.MusicPolicy = PolicyEveryone
	}
	if !slices.Contains(ShareUploadLimits, s.ShareUploadLimitKbps) {
		s.ShareUploadLimitKbps = 0
	}
	if s.Port < 1024 || s.Port > 65535 {
		s.Port = DefaultPort
	}
	if s.PortMapping != PortMappingOn && s.PortMapping != PortMappingOff {
		s.PortMapping = ""
	}
	if len(s.HostOn) > maxHostOn {
		s.HostOn = ""
	}
	if len(s.HostRoom) > maxHostOn {
		s.HostOn, s.HostRoom = "", "" // never another room than the one chosen
	}
	if s.RandomPort && (s.Port < RandomPortMin || s.Port > RandomPortMax) {
		s.RandomPort = false // the port was changed by hand
	}
	clampPrefs(s.Users)
	for len(s.Users) > maxUsers {
		for k := range s.Users {
			delete(s.Users, k)
			break
		}
	}
	clampPrefs(s.ShareAudioUsers)
	for len(s.ShareAudioUsers) > maxUsers {
		for k := range s.ShareAudioUsers {
			delete(s.ShareAudioUsers, k)
			break
		}
	}
}

func (s Settings) clone() Settings {
	if s.Users != nil {
		m := make(map[string]UserPref, len(s.Users))
		for k, v := range s.Users {
			m[k] = v
		}
		s.Users = m
	}
	if s.ShareAudioUsers != nil {
		m := make(map[string]UserPref, len(s.ShareAudioUsers))
		for k, v := range s.ShareAudioUsers {
			m[k] = v
		}
		s.ShareAudioUsers = m
	}
	return s
}

// User returns the preference for key, defaulting to 100% and unmuted.
func (s Settings) User(key string) UserPref {
	if u, ok := s.Users[key]; ok {
		return u
	}
	return UserPref{Percent: 100}
}

// ShareAudioPref returns the playback preference for the sound of the share of
// key, defaulting to 100% and unmuted.
func (s Settings) ShareAudioPref(key string) UserPref {
	if u, ok := s.ShareAudioUsers[key]; ok {
		return u
	}
	return UserPref{Percent: 100}
}

// Store holds the settings and saves them with a debounce.
type Store struct {
	path string

	mu        sync.Mutex
	s         Settings
	timer     *time.Timer
	dirty     bool
	closed    bool
	note      string
	failures  int
	retryBase time.Duration
	flushMu   sync.Mutex
	saveErr   string
}

// Open loads the settings at path. A missing file gives defaults. A corrupt
// file is renamed to path+".bak" and defaults are used; Note then says so.
// An empty path gives an in-memory store.
func Open(path string) *Store {
	st := &Store{path: path, s: Default(), retryBase: time.Second}
	if path == "" {
		return st
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		st.note = "Settings could not be read: " + err.Error()
	default:
		s := Default()
		s.NoiseMode = "" // absent in the file means: decide from the old key
		if err := json.Unmarshal(data, &s); err != nil {
			_ = os.Remove(path + ".bak")
			if rerr := os.Rename(path, path+".bak"); rerr != nil {
				st.note = "Settings file is damaged and could not be backed up."
			} else {
				st.note = "Settings file was damaged. It was kept as config.json.bak and defaults are used."
			}
		} else {
			s.NoiseMode = resolveNoiseMode(data, s.NoiseMode)
			s.clamp()
			st.s = s
		}
	}
	return st
}

// Note describes a problem found while loading, or "".
func (st *Store) Note() string { return st.note }

// Path returns the file path.
func (st *Store) Path() string { return st.path }

// Get returns a copy of the settings.
func (st *Store) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.s.clone()
}

// Update applies f to a copy, validates the result, stores it, and schedules
// a save.
func (st *Store) Update(f func(*Settings)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	n := st.s.clone()
	f(&n)
	n.clamp()
	st.s = n
	st.dirty = true
	if st.path == "" || st.closed {
		return
	}
	if st.timer == nil {
		st.timer = time.AfterFunc(SaveDelay, st.timerFlush)
	} else {
		st.timer.Reset(SaveDelay)
	}
}

// SetRandomPort switches the random port on or off. Switching it on picks one
// port from RandomPortMin to RandomPortMax, once (it is stored, so saved
// rooms and forwarded ports keep working); switching it off goes back to the
// default port.
func (st *Store) SetRandomPort(on bool) {
	st.Update(func(s *Settings) {
		switch {
		case on && s.RandomPort:
		case on:
			s.RandomPort = true
			s.Port = RandomPortMin + randomN(RandomPortMax-RandomPortMin+1)
		default:
			s.RandomPort = false
			s.Port = DefaultPort
		}
	})
}

func randomN(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return int(time.Now().UnixNano() % int64(n))
	}
	return int(v.Int64())
}

// MoveHostPrefs carries the per-person volumes, mutes and share-sound settings
// kept for one host key over to another, for a room that moved (its host key
// changed, the people did not). The old entries are dropped.
func (st *Store) MoveHostPrefs(from, to [32]byte) {
	if from == to {
		return
	}
	fp, tp := hex.EncodeToString(from[:])+"|", hex.EncodeToString(to[:])+"|"
	move := func(m map[string]UserPref) {
		for k, v := range m {
			if len(k) >= len(fp) && k[:len(fp)] == fp {
				if _, has := m[tp+k[len(fp):]]; !has {
					m[tp+k[len(fp):]] = v
				}
				delete(m, k)
			}
		}
	}
	st.Update(func(s *Settings) {
		move(s.Users)
		move(s.ShareAudioUsers)
	})
}

// SetUser stores a per-user preference; default values remove the entry.
func (st *Store) SetUser(key string, p UserPref) {
	st.Update(func(s *Settings) {
		if p.Percent == 100 && !p.Muted {
			delete(s.Users, key)
			return
		}
		if s.Users == nil {
			s.Users = map[string]UserPref{}
		}
		if _, ok := s.Users[key]; !ok && len(s.Users) >= maxUsers {
			return
		}
		s.Users[key] = p
	})
}

// SetShareAudioPref stores the playback preference for the sound of the share
// of key; default values remove the entry.
func (st *Store) SetShareAudioPref(key string, p UserPref) {
	st.Update(func(s *Settings) {
		if p.Percent == 100 && !p.Muted {
			delete(s.ShareAudioUsers, key)
			return
		}
		if s.ShareAudioUsers == nil {
			s.ShareAudioUsers = map[string]UserPref{}
		}
		if _, ok := s.ShareAudioUsers[key]; !ok && len(s.ShareAudioUsers) >= maxUsers {
			return
		}
		s.ShareAudioUsers[key] = p
	})
}

// Flush writes pending changes now.
func (st *Store) Flush() error {
	st.flushMu.Lock()
	defer st.flushMu.Unlock()
	st.mu.Lock()
	if !st.dirty || st.path == "" {
		st.mu.Unlock()
		return nil
	}
	data, err := json.MarshalIndent(st.s, "", "  ")
	st.dirty = false
	st.mu.Unlock()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(st.path), 0o700)
	}
	if err == nil {
		err = atomicfile.Write(st.path, data, 0o600)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if err != nil {
		st.dirty = true
		st.failures++
		st.saveErr = err.Error()
		return err
	}
	st.failures, st.saveErr = 0, ""
	return nil
}

// timerFlush is the debounce callback: a failed save is retried with backoff
// (1 s, 2 s, 4 s, up to 30 s) instead of being dropped.
func (st *Store) timerFlush() {
	if err := st.Flush(); err == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed || st.timer == nil {
		return
	}
	d := st.retryBase << min(st.failures-1, 5)
	st.timer.Reset(min(d, 30*time.Second))
}

// SaveError describes a lasting failure to write the file, or "".
func (st *Store) SaveError() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.failures < 2 {
		return ""
	}
	return st.saveErr
}

// Close flushes and stops the debounce timer. Later updates are kept in
// memory only.
func (st *Store) Close() error {
	st.mu.Lock()
	st.closed = true
	if st.timer != nil {
		st.timer.Stop()
	}
	st.mu.Unlock()
	return st.Flush()
}

// PortString is a helper for the UI.
func (s Settings) PortString() string { return strconv.Itoa(s.Port) }

// resolveNoiseMode settles the noise mode of a file just read. A valid
// noiseMode wins. Otherwise the older boolean noiseSuppression decides: false
// is off, true is ai. Without either (or with unusable values) it is ai.
func resolveNoiseMode(data []byte, got NoiseMode) NoiseMode {
	if got.valid() {
		return got
	}
	var legacy struct {
		NoiseSuppression *bool `json:"noiseSuppression"`
	}
	// The type of the old key may be wrong in a hand-edited file; then it is
	// ignored.
	if json.Unmarshal(data, &legacy) == nil && legacy.NoiseSuppression != nil && !*legacy.NoiseSuppression {
		return NoiseOff
	}
	return NoiseAI
}
