package engine

import (
	"encoding/json"
	"errors"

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

// PrepareRestart writes the encrypted, short-lived resume file for the new
// process, bound to token (which the new process gets on its command line).
// Call it just before starting the new program; if starting fails, call
// CancelRestart. Outside a room it writes nothing.
func (e *Engine) PrepareRestart(token string) (RestartKind, error) {
	if e.opt.DataDir == "" {
		return RestartNone, errors.New("engine: no data directory")
	}
	e.mu.Lock()
	sess, srv, hostKey := e.sess, e.srv, e.hostKey
	e.mu.Unlock()
	if sess == nil {
		return RestartNone, nil
	}
	if srv != nil {
		st := srv.ExportResume()
		if err := resume.Save(e.opt.DataDir, resume.KindHost, token, resume.HostTTL, st); err != nil {
			return RestartNone, err
		}
		return RestartHost, nil
	}
	room, ok := e.rooms.Get(hostKey)
	if !ok {
		return RestartNone, nil // not admitted yet: nothing to rejoin
	}
	if err := resume.Save(e.opt.DataDir, resume.KindGuest, token, resume.GuestTTL, resume.GuestState{RoomID: room.ID()}); err != nil {
		return RestartNone, err
	}
	return RestartGuest, nil
}

// CancelRestart deletes a resume file written by PrepareRestart.
func (e *Engine) CancelRestart() {
	if e.opt.DataDir != "" {
		resume.Remove(e.opt.DataDir)
	}
}

// CloseForUpdate is Close for a restart that brings the room back: a hosted
// room is not closed but handed over (clients are told to wait), a guest
// leaves normally.
func (e *Engine) CloseForUpdate() {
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
		var st server.ResumeState
		if json.Unmarshal(raw, &st) != nil {
			return RestartNone, ErrNoResume
		}
		e.setResuming("Updating… restoring the room")
		if err := e.host(&st); err != nil {
			e.setResuming("")
			return RestartNone, err
		}
		return RestartHost, nil
	case resume.KindGuest:
		var g resume.GuestState
		if json.Unmarshal(raw, &g) != nil {
			return RestartNone, ErrNoResume
		}
		e.setResuming("Updating… rejoining")
		if err := e.JoinRoom(g.RoomID); err != nil {
			e.setResuming("")
			return RestartNone, err
		}
		return RestartGuest, nil
	}
	return RestartNone, ErrNoResume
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
