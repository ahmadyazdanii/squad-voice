package engine

import (
	"encoding/json"
	"errors"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/resume"
	"squadvoice/internal/server"
)

// Update restarts. The app restarts itself to install an update; these methods
// let a call survive that (see docs/10-updates.md).

// ErrNoResume means there was nothing to resume.
var ErrNoResume = errors.New("engine: nothing to resume")

// RestartKind tells what PrepareRestart saved.
type RestartKind string

// Kinds.
const (
	RestartNone  RestartKind = ""      // not in a room: nothing to carry over
	RestartGuest RestartKind = "guest" // the new process rejoins the room
	RestartHost  RestartKind = "host"  // the new process hosts the room again
)

// hostPayload is the payload of a host resume file: the server state, and next
// to it (embedded, so old files stay readable and a missing "self" means
// nothing to restore) the host user's own call state.
type hostPayload struct {
	server.ResumeState
	Self json.RawMessage `json:"self,omitempty"`
	// Carry is the room's identity and documents (see hostCarry); a file
	// without it (written before) resumes with what the data directory holds.
	Carry *hostCarry `json:"carry,omitempty"`
	// RelayID is the saved relay the room was hosted on (empty: hosted on this PC).
	RelayID string `json:"relay,omitempty"`
}

// PrepareRestart writes the encrypted, short-lived resume file for the new
// process, bound to token (which the new process gets on its command line).
// Besides the room it carries the user's own call state: mute and deafen, the
// screen share, the music and the shares being watched (see selfstate.go).
// Call it just before starting the new program; if starting fails, call
// CancelRestart. Outside a room it writes nothing.
func (e *Engine) PrepareRestart(token string) (RestartKind, error) {
	kind, err := e.writeResume(token)
	e.mu.Lock()
	if err == nil && kind != RestartNone {
		e.restartToken = token
	} else {
		e.restartToken = ""
	}
	e.mu.Unlock()
	return kind, err
}

func (e *Engine) writeResume(token string) (RestartKind, error) {
	if e.opt.DataDir == "" {
		return RestartNone, errors.New("engine: no data directory")
	}
	e.mu.Lock()
	sess, srv, lh, rh, hostKey := e.sess, e.srv, e.lh, e.rh, e.hostKey
	e.mu.Unlock()
	if sess == nil {
		return RestartNone, nil
	}
	room := func() (client.Room, bool) { return e.rooms.Get(hostKey) }
	if srv == nil && rh == nil {
		if _, ok := room(); !ok {
			return RestartNone, nil // not admitted yet: nothing to rejoin
		}
	}
	self, err := e.selfState().Encode()
	if err != nil {
		return RestartNone, err
	}
	if rh != nil {
		p := hostPayload{Self: self, Carry: exportRelayCarry(rh), RelayID: rh.rel.ID()}
		if err := resume.Save(e.opt.DataDir, resume.KindHost, token, resume.HostTTL, p); err != nil {
			return RestartNone, err
		}
		return RestartHost, nil
	}
	if srv != nil {
		rs := srv.ExportResume()
		p := hostPayload{ResumeState: rs, Self: self, Carry: exportCarry(lh, rs.Admitted)}
		if err := resume.Save(e.opt.DataDir, resume.KindHost, token, resume.HostTTL, p); err != nil {
			return RestartNone, err
		}
		return RestartHost, nil
	}
	r, _ := room()
	if err := resume.Save(e.opt.DataDir, resume.KindGuest, token, resume.GuestTTL, resume.GuestState{RoomID: r.ID(), Self: self}); err != nil {
		return RestartNone, err
	}
	return RestartGuest, nil
}

// CancelRestart deletes a resume file written by PrepareRestart.
func (e *Engine) CancelRestart() {
	e.mu.Lock()
	e.restartToken = ""
	e.mu.Unlock()
	if e.opt.DataDir != "" {
		resume.Remove(e.opt.DataDir)
	}
}

// CloseForUpdate is Close for a restart that brings the room back: a hosted
// room is not closed but handed over (clients are told to wait), a guest
// leaves normally.
//
// The resume file is written again first: PrepareRestart ran before the new
// program was started, and the user may have muted, stopped a share or changed
// anything else since. The new process only reads the file once this one has
// let go of the single-instance lock, which is after this call.
func (e *Engine) CloseForUpdate() {
	e.mu.Lock()
	token := e.restartToken
	e.mu.Unlock()
	if token != "" {
		_, _ = e.writeResume(token) // on an error the first file stays
	}
	e.handoff.Store(true)
	e.Close()
}

// ResumeAfterUpdate continues what the previous process saved: it hosts the
// restored room again, or rejoins the room as a guest. token comes from the
// command line. Any problem with the file means nothing is resumed (the file
// is deleted either way).
func (e *Engine) ResumeAfterUpdate(token string) (RestartKind, error) {
	if e.opt.DataDir == "" {
		return RestartNone, ErrNoResume
	}
	kind, raw, err := resume.LoadAny(e.opt.DataDir, token)
	if err != nil {
		return RestartNone, ErrNoResume
	}
	switch kind {
	case resume.KindHost:
		var p hostPayload
		if json.Unmarshal(raw, &p) != nil {
			return RestartNone, ErrNoResume
		}
		self, serr := resume.Decode(p.Self)
		e.applySelfMute(self, serr)
		e.setResuming("Updating… restoring the room")
		var herr error
		if p.RelayID != "" {
			// The carry names the room that was hosted; hostRelay comes back into it.
			var room e2e.RoomID
			if p.Carry != nil {
				room = p.Carry.Room
			}
			herr = e.hostRelay(p.RelayID, room, p.Carry)
		} else {
			herr = e.host(&p.ResumeState, p.Carry)
		}
		if err := herr; err != nil {
			e.setResuming("")
			return RestartNone, err
		}
		e.startRestore(self)
		return RestartHost, nil
	case resume.KindGuest:
		var g resume.GuestState
		if json.Unmarshal(raw, &g) != nil {
			return RestartNone, ErrNoResume
		}
		self, serr := resume.Decode(g.Self)
		e.applySelfMute(self, serr)
		e.setResuming("Updating… rejoining")
		if err := e.JoinRoom(g.RoomID); err != nil {
			e.setResuming("")
			return RestartNone, err
		}
		e.startRestore(self)
		return RestartGuest, nil
	}
	return RestartNone, ErrNoResume
}

// startRestore begins restoring the rest of the self state once the session is
// up. Mute and deafen were applied before the session existed.
func (e *Engine) startRestore(self *resume.SelfState) {
	if !needsRestore(self) {
		return
	}
	if sess := e.cur.Load(); sess != nil {
		go e.restoreSelf(sess, self)
	}
}

func (e *Engine) setResuming(s string) {
	e.mu.Lock()
	e.resuming = s
	e.mu.Unlock()
	e.notify()
}

// Poke wakes the listeners of Changes, for state outside the engine that the
// window shows (the updater).
func (e *Engine) Poke() { e.notify() }
