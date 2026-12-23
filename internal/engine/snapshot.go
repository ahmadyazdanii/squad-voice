package engine

import (
	"math"
	"sort"
	"time"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/dsp"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/server"
	"squadvoice/internal/udpsock"
)

// Phase is the connection phase the UI shows.
type Phase int

// Phases.
const (
	PhaseIdle Phase = iota
	PhaseConnecting
	PhaseWaiting
	PhaseConnected
	PhaseReconnecting
)

// UserView is one user in the room.
type UserView struct {
	ID          uint8
	Name        string
	Self        bool
	Host        bool
	Muted       bool
	Deafened    bool
	ServerMuted bool
	PingMs      int
	// LossPct is the loss on this person's own connection: for others, the
	// worse of their uplink (measured by the server) and their downlink
	// (reported by their client); for Self, the worse of the two known
	// figures.
	LossPct int
	// UpLossPct and DownLossPct are only set for Self (-1: not known), and
	// only when the connection runs over a real network (not when hosting,
	// where it is loopback). LinkKnown reports whether to show them.
	UpLossPct, DownLossPct int
	LinkKnown              bool
	Speaking               bool
	// Sharing and SharePaused: the user shares their screen (from the
	// roster). Watching: the user watches at least one share. Viewing: this
	// client has a viewer open for the user (see Engine.Watch).
	Sharing, SharePaused, Watching, Viewing bool
	// ShareAudio: the user's share has sound (from the roster).
	ShareAudio bool
	// Local playback settings (not for Self).
	VolumePct  int
	LocalMuted bool
}

// HostView is the host-only part of a Snapshot.
type HostView struct {
	Pending []server.PendingInfo
	Invites []invite.Info
	Members []server.MemberInfo
	Locked  bool
	Network server.NetworkStatus
	// Mode says where the room is hosted; Relay is set for a room on a relay.
	Mode  HostMode
	Relay *RelayStatusView
	// SharePolicy says who may share their screen; ShareUploadLimitKbps caps
	// the video the host relays (0 = automatic).
	SharePolicy          config.SharePolicy
	ShareUploadLimitKbps int
	// MusicPolicy says who may play music.
	MusicPolicy config.SharePolicy
}

// DataView is the network use of the session since it began: UDP payload plus
// IP and UDP headers, loopback (the host's own client) excluded. The rates
// are averages over about 2 s.
//
// Up and Down are everything this process sent and received. The Video fields
// are the screen share part of it: the video this client sent or received and,
// for a host, the video its server relays (to viewers, and in from sharers,
// repairs included). The Voice fields are the rest (voice, control, pings). A
// host's own client talks to its server over loopback, which is counted
// nowhere, so nothing is counted twice.
type DataView struct {
	UpKbps, DownKbps   float64
	UpBytes, DownBytes uint64

	VideoUpKbps, VideoDownKbps   float64
	VideoUpBytes, VideoDownBytes uint64
	VoiceUpKbps, VoiceDownKbps   float64
	VoiceUpBytes, VoiceDownBytes uint64
	// The music player part: what this client sent as the player, received as a
	// listener and, for a host, relays.
	MusicUpKbps, MusicDownKbps   float64
	MusicUpBytes, MusicDownBytes uint64
}

// newDataView splits the totals of a meter into voice and video. The video
// part is clamped to the total, so a sample taken between the two counters
// never shows a negative voice figure.
func newDataView(r udpsock.Rates, tu, td, vu, vd, mu, md uint64) DataView {
	vu, vd = min(vu, tu), min(vd, td)
	mu, md = min(mu, tu-vu), min(md, td-vd)
	vk := func(video, total float64) float64 { return math.Min(video, total) }
	d := DataView{
		UpKbps: r.Up, DownKbps: r.Down, UpBytes: tu, DownBytes: td,
		VideoUpKbps: vk(r.VideoUp, r.Up), VideoDownKbps: vk(r.VideoDown, r.Down),
		VideoUpBytes: vu, VideoDownBytes: vd,
		MusicUpKbps: math.Min(r.MusicUp, math.Max(r.Up-vk(r.VideoUp, r.Up), 0)), MusicDownKbps: math.Min(r.MusicDown, math.Max(r.Down-vk(r.VideoDown, r.Down), 0)),
		MusicUpBytes: mu, MusicDownBytes: md,
		VoiceUpBytes: tu - vu - mu, VoiceDownBytes: td - vd - md,
	}
	d.VoiceUpKbps, d.VoiceDownKbps = d.UpKbps-d.VideoUpKbps-d.MusicUpKbps, d.DownKbps-d.VideoDownKbps-d.MusicDownKbps
	return d
}

// Snapshot is a consistent view for the UI.
type Snapshot struct {
	Phase   Phase
	Hosting bool
	// HostMode: where the room being hosted lives (HostNone when not hosting).
	HostMode HostMode
	// RelayRoom: the room (hosted or joined) lives on a private relay. OwnerAway:
	// it is a relay room whose owner is not here, so the members run it
	// themselves (docs/02 2.15); names are the ones the owner signed.
	RelayRoom, OwnerAway bool
	// RoomName is the owner's name of a room on a relay, for the owner and for
	// those in it (empty: none; docs/14, 14.14).
	RoomName   string
	SafetyCode string
	// EndReason is set after a session ended on its own or was left; the UI
	// shows EndText until DismissEnded or the next Host or Join.
	EndReason client.Reason
	EndText   string

	Users []UserView
	Self  UserView

	Muted, Deafened bool
	MicTest         bool
	Talking         bool

	// AudioRunning is true while streams run; the UI animates meters then.
	AudioRunning bool
	MicLevelDB   float64
	MicPeakDB    float64
	AudioError   string
	// ThresholdDB is the voice-activation threshold in effect, in dBFS: the live
	// automatic one, or the manual one.
	ThresholdDB float64

	// EchoStatus says what echo cancellation does now: "Active (speakers)",
	// "Active", "Off (headphones)", "Off (headset)" or "Off".
	EchoStatus string
	// EchoDiag holds the echo canceller's figures (zero when it is not running).
	EchoDiag EchoDiagView

	// Data is set while in a room.
	Data DataView

	Host *HostView

	// ShareCaps says whether this room supports screen sharing and lets this
	// user share now; MyShare describes this user's own share.
	ShareCaps ShareCapsView
	MyShare   MyShareView
	// SharePickerRequests grows each time the share hotkey wants the source
	// picker (see Engine.SharePickerRequests).
	SharePickerRequests uint64
	// Music is the state of the music player (see MusicView).
	Music MusicView
	// HostUpdating: the host announced a restart for an update and this client
	// waits for it to come back.
	HostUpdating bool
	// Resuming is a short message while this app rejoins or restores a room
	// after its own update ("Updating... rejoining"); empty otherwise.
	Resuming string
}

// ReasonText turns an end reason into a message for the user.
func ReasonText(r client.Reason) string {
	switch r {
	case client.ReasonLeft:
		return "You left the room."
	case client.ReasonUnreachable:
		return "Could not reach the host. The host may be offline, or the invite expired, was used up, or was revoked."
	case client.ReasonDenied:
		return "The host denied your request to join."
	case client.ReasonKicked:
		return "You were removed from the room by the host."
	case client.ReasonHostClosed:
		return "The host closed the room."
	case client.ReasonFull:
		return "The room is full."
	case client.ReasonLocked:
		return "The host has locked the room."
	case client.ReasonInvalidInvite:
		return "That invite is not valid."
	case client.ReasonUpdateRequired:
		return "This room uses a different version of SquadVoice than yours. Update SquadVoice to join (the host may need to update too)."
	}
	return ""
}

// Snapshot captures the current state.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	sess, srv, rh, end, dismissed := e.sess, e.srv, e.rh, e.endReason, e.dismissGen == e.gen
	e.mu.Unlock()

	var s Snapshot
	s.EndReason, s.EndText = end, ReasonText(end)
	s.Muted = e.muted.Load() || e.deaf.Load()
	s.Deafened = e.deaf.Load()
	s.MicTest = e.micTest.Load()
	s.Talking = e.selfTalking.Load()
	s.AudioRunning = e.audioRun.Load()
	if s.AudioRunning {
		s.MicLevelDB = bitsf64(e.levelBits.Load())
		s.MicPeakDB = bitsf64(e.peakBits.Load())
	} else {
		s.MicLevelDB, s.MicPeakDB = dsp.FloorDB, dsp.FloorDB
	}
	s.AudioError = e.audioError()
	s.EchoStatus = e.echo.statusText()
	s.EchoDiag = e.diagView()
	s.ThresholdDB = bitsf64(e.thrBits.Load())

	if sess == nil {
		return s
	}
	st := sess.Status()
	s.Hosting = srv != nil || rh != nil
	switch {
	case rh != nil:
		s.HostMode = HostRelay
	case srv != nil:
		s.HostMode = HostLocal
	}
	s.RelayRoom, s.OwnerAway = st.RelayRoom || rh != nil, st.OwnerAway
	if meter := e.meter.Load(); meter != nil {
		tu, td := meter.Totals()
		vu, vd := meter.VideoTotals()
		mu, md := meter.MusicTotals()
		s.Data = newDataView(meter.AllRates(time.Now()), tu, td, vu, vd, mu, md)
	}
	if rh != nil {
		s.RoomName = e.hostedName(rh)
	}
	s.SharePickerRequests = e.sh.picker.Load()
	s.MyShare = e.myShareView()
	s.ShareCaps = e.shareCapsView(sess)
	s.SafetyCode = st.SafetyCode
	s.HostUpdating = st.HostRestarting
	e.mu.Lock()
	s.Resuming = e.resuming
	e.mu.Unlock()
	switch st.State {
	case client.StateConnecting:
		s.Phase = PhaseConnecting
	case client.StateWaiting:
		s.Phase = PhaseWaiting
	case client.StateConnected:
		s.Phase = PhaseConnected
	case client.StateReconnecting:
		s.Phase = PhaseReconnecting
	case client.StateEnded:
		s.Phase = PhaseIdle
		if !dismissed {
			s.EndReason, s.EndText = st.Reason, ReasonText(st.Reason)
		}
		return s
	}
	if s.Phase == PhaseConnected || s.Phase == PhaseReconnecting {
		if !s.Hosting {
			s.RoomName = st.RoomName
		}
		now := time.Now().UnixNano()
		for _, u := range st.Roster {
			v := UserView{
				ID: u.ID, Name: u.Name, Host: u.Flags&proto.FlagHost != 0,
				Muted: u.Flags&proto.FlagMuted != 0, Deafened: u.Flags&proto.FlagDeafened != 0,
				ServerMuted: u.Flags&proto.FlagServerMuted != 0,
				PingMs:      int(u.Ping), LossPct: int(u.Loss), VolumePct: 100,
				Sharing: u.Flags&proto.FlagSharing != 0, SharePaused: u.Flags&proto.FlagSharePaused != 0, ShareAudio: u.Flags&proto.FlagShareAudio != 0,
				Watching: u.Flags&proto.FlagWatching != 0, Viewing: e.viewing(u.ID),
			}
			if u.ID == st.UserID {
				v.Self = true
				v.Muted, v.Deafened = s.Muted, s.Deafened
				v.PingMs = int(st.RTT / time.Millisecond)
				v.UpLossPct, v.DownLossPct = st.UpLossPct, st.DownLossPct
				v.LossPct = max(st.UpLossPct, st.DownLossPct, 0)
				v.LinkKnown = srv == nil // the host's own client talks over loopback (a relay host's goes over the network)
				v.Speaking = s.Talking
				s.Self = v
			} else if rm := e.remoteByID(u.ID); rm != nil {
				v.VolumePct = int(gainPct(rm))
				v.LocalMuted = rm.muted.Load()
				v.Speaking = time.Duration(now-rm.lastActive.Load()) < speakingHold && !s.Deafened
			}
			s.Users = append(s.Users, v)
		}
		sort.SliceStable(s.Users, func(i, j int) bool {
			if s.Users[i].Self != s.Users[j].Self {
				return s.Users[i].Self
			}
			return s.Users[i].ID < s.Users[j].ID
		})
	}
	s.Music = e.musicView(sess, s.Users, int(st.UserID))
	if rh != nil {
		pol := rh.room.Policies()
		rh.mu.Lock()
		locked := rh.locked
		rh.mu.Unlock()
		s.Host = &HostView{
			Pending: rh.pending(), Invites: rh.invites(), Members: rh.memberList(), Locked: locked,
			SharePolicy: pol.Share, ShareUploadLimitKbps: pol.VideoLimitKbps, MusicPolicy: pol.Music,
			Mode: HostRelay, Relay: rh.status(),
		}
	}
	if srv != nil {
		s.Host = &HostView{
			Pending: e.pendingViews(sess, srv), Invites: srv.Invites(), Members: srv.Members(),
			Locked: srv.Locked(), Network: srv.Status(),
			SharePolicy: policyName(srv.SharePolicy()), ShareUploadLimitKbps: srv.ShareUploadLimit(),
			MusicPolicy: musicHostPolicy(srv), Mode: HostLocal,
		}
	}
	return s
}

// audioError describes a capture or render problem for the banner.
func (e *Engine) audioError() string {
	e.stMu.Lock()
	cs, rs := e.capState, e.renState
	e.stMu.Unlock()
	msg := ""
	if cs.Phase == audio.PhaseRetrying && cs.Err != nil {
		msg = "Microphone: " + cs.Err.Error()
	}
	if rs.Phase == audio.PhaseRetrying && rs.Err != nil {
		if msg != "" {
			msg += "\n"
		}
		msg += "Speakers: " + rs.Err.Error()
	}
	return msg
}

func gainPct(rm *remote) float32 {
	return float32(math.Round(float64(math.Float32frombits(rm.gain.Load())) * 100))
}

// SetMeterDetail asks for a fine-grained mic level in Activity (the settings
// meter) instead of the coarser level the voice circle needs.
func (e *Engine) SetMeterDetail(on bool) { e.meterDetail.Store(on) }

// Activity returns a cheap signature of the continuously changing visible
// state: the quantized mic level and the self and remote speaking indicators.
// The UI redraws only when it changes. The level is clamped to -60..-10 dBFS
// (what the voice circle shows), so room noise below that never changes it.
func (e *Engine) Activity() uint64 {
	if !e.audioRun.Load() {
		return 0
	}
	level := bitsf64(e.levelBits.Load())
	var sig uint64 = 1
	if e.meterDetail.Load() {
		q := func(db float64) uint64 { return uint64(meterPos(db) * 80) }
		sig += q(level)<<1 + q(bitsf64(e.peakBits.Load()))<<9
		if e.autoSens.Load() {
			sig += q(bitsf64(e.thrBits.Load())) << 22 // the live marker moves
		}
		if m := e.meter.Load(); m != nil {
			// What the settings screen shows: rates in whole kbit/s, total in 0.1 MB.
			r := m.AllRates(time.Now())
			tu, td := m.Totals()
			d := uint64(math.Round(r.Up))&0xfff | (uint64(math.Round(r.Down))&0xfff)<<12 | ((tu+td)/100_000)<<24
			sig = sig*1000003 + d
			sig = sig*1000003 + uint64(math.Round(r.VideoUp))&0xfff | (uint64(math.Round(r.VideoDown))&0xfff)<<12
			sig = sig*1000003 + uint64(math.Round(r.MusicUp))&0xfff | (uint64(math.Round(r.MusicDown))&0xfff)<<12
		}
	} else {
		sig += uint64(math.Min(1, math.Max(0, (level+60)/50))*48) << 1
	}
	if e.selfTalking.Load() {
		sig |= 1 << 20
	}
	now := time.Now().UnixNano()
	for i := range e.remotes {
		if rm := e.remotes[i].Load(); rm != nil && time.Duration(now-rm.lastActive.Load()) < speakingHold {
			sig = sig*31 + uint64(i) + 1
		}
	}
	return sig
}

func meterPos(db float64) float64 { return math.Min(1, math.Max(0, (db+80)/80)) }
