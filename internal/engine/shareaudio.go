package engine

import (
	"math"
	"os"
	"sync/atomic"

	"squadvoice/internal/config"
	"squadvoice/internal/proto"
	"squadvoice/internal/share"
)

// Share sound on the viewer side: one AudioReceiver per watched sharer, mixed
// into the render path next to the voices. See docs/08-screen-share.md.

// shareAudio is the playback state of the sound of one watched share. The
// render thread reads it through Engine.sh.aud.
type shareAudio struct {
	rcv     *share.AudioReceiver
	gain    atomic.Uint32 // float32 bits, volume as a factor (0..2)
	muted   atomic.Bool
	present atomic.Bool // the roster says the share has sound
}

func newShareAudio(pref config.UserPref) (*shareAudio, error) {
	r, err := share.NewAudioReceiver(nil)
	if err != nil {
		return nil, err
	}
	a := &shareAudio{rcv: r}
	a.apply(pref)
	return a, nil
}

func (a *shareAudio) apply(p config.UserPref) {
	a.gain.Store(math.Float32bits(float32(min(max(p.Percent, 0), 200)) / 100))
	a.muted.Store(p.Muted)
}

func (a *shareAudio) pref() config.UserPref {
	return config.UserPref{Percent: int(math.Round(float64(math.Float32frombits(a.gain.Load())) * 100)), Muted: a.muted.Load()}
}

// ShareAudioView is what the viewer window shows about the sound of a share.
type ShareAudioView struct {
	// Present: the share has sound (the roster says so, or sound arrives).
	Present bool
	// Percent is the playback volume (0-200) and Muted the mute of this sound
	// alone (voice is not affected); both are remembered per sharer.
	Percent int
	Muted   bool
	// Playing is true while sound packets arrive.
	Playing bool
	// OffsetMs is how late the sound is relative to the picture, in ms (the
	// receiver keeps it within about 200).
	OffsetMs int
}

// ShareAudio returns the sound state of the share of user uid; the zero value
// without a viewer for uid.
func (e *Engine) ShareAudio(uid uint8) ShareAudioView {
	a := e.sh.aud[uid].Load()
	if a == nil {
		return ShareAudioView{Percent: 100}
	}
	st := a.rcv.Stats()
	p := a.pref()
	return ShareAudioView{
		Present: a.present.Load() || st.Active, Percent: p.Percent, Muted: p.Muted,
		Playing: st.Active, OffsetMs: st.OffsetMs,
	}
}

// SetShareVolume sets the playback volume of the sound of user uid's share, in
// percent (0-200). It is kept for this sharer in this room.
func (e *Engine) SetShareVolume(uid uint8, percent int) {
	e.setSharePref(uid, func(p *config.UserPref) { p.Percent = min(max(percent, 0), 200) })
}

// SetShareMuted mutes or unmutes the sound of user uid's share for this
// listener only. It is kept for this sharer in this room.
func (e *Engine) SetShareMuted(uid uint8, muted bool) {
	e.setSharePref(uid, func(p *config.UserPref) { p.Muted = muted })
}

func (e *Engine) setSharePref(uid uint8, edit func(*config.UserPref)) {
	a := e.sh.aud[uid].Load()
	if a == nil {
		return
	}
	p := a.pref()
	edit(&p)
	a.apply(p)
	e.sh.mu.Lock()
	var name string
	if ent := e.sh.viewers[uid]; ent != nil {
		name = ent.name
	}
	e.sh.mu.Unlock()
	if name != "" {
		e.mu.Lock()
		hk := e.hostKey
		e.mu.Unlock()
		e.cfg.SetShareAudioPref(config.UserKey(hk, name), p)
	}
	e.notify()
}

// sharePref is the stored preference for the sound of the share of name.
func (e *Engine) sharePref(name string) config.UserPref {
	e.mu.Lock()
	hk := e.hostKey
	e.mu.Unlock()
	return e.cfg.Get().ShareAudioPref(config.UserKey(hk, name))
}

// onShareAudio runs on the client's receive goroutine for each relayed frame
// of share sound. Only the sound of shares this client watches is kept.
func (e *Engine) onShareAudio(sharer uint8, h proto.ShareAudioHeader, opus []byte) {
	a := e.sh.aud[sharer].Load()
	if a == nil {
		return
	}
	if d := e.opt.VideoDropIn; d != nil && d() {
		return // loss injection in tests drops sound like video
	}
	a.rcv.Push(h, opus)
}

// mixShare adds the share sound of every watched sharer into r.shL and r.shR
// (zeroed first) and reports whether there is any in them. Every receiver is
// popped, also while deaf or muted, so that it keeps its pace and stays in step
// with the picture. It runs on the render thread and does not allocate.
func (e *Engine) mixShare(deaf bool) bool {
	r := &e.ren
	clear(r.shL[:])
	clear(r.shR[:])
	any := false
	for i := range e.sh.aud {
		a := e.sh.aud[i].Load()
		if a == nil {
			continue
		}
		if !a.rcv.Pop(r.shTmp[:]) || deaf || a.muted.Load() {
			continue
		}
		g := math.Float32frombits(a.gain.Load())
		for j := 0; j < frameSamples; j++ {
			r.shL[j] += r.shTmp[2*j] * g
			r.shR[j] += r.shTmp[2*j+1] * g
		}
		any = true
	}
	return any
}

// shareAudioSupported says whether this client can capture sound for a share,
// and if not why, in words for the user.
func (e *Engine) shareAudioSupported() (bool, string) {
	if e.opt.ShareAudio != nil || share.AudioSupported() {
		return true, ""
	}
	return false, "Needs Windows 10 version 2004 or newer."
}

// audioRequest decides what sound a share of src carries, if the setting is
// on: the sound of the shared window's program for a window, the sound of the
// whole computer without SquadVoice itself for a screen.
func (e *Engine) audioRequest(src share.Source) *share.AudioRequest {
	if !e.cfg.Get().ShareAudio {
		return nil
	}
	info := src.Info()
	if info.Kind == share.KindScreen {
		return &share.AudioRequest{PID: uint32(os.Getpid()), Exclude: true}
	}
	return &share.AudioRequest{PID: info.PID}
}
