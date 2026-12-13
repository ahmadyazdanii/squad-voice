package engine

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/proto"
	"squadvoice/internal/resume"
)

// Your own call state across an update restart: mute and deafen, the screen
// share, the music you play and the shares you watch. PrepareRestart saves it
// in the resume file; ResumeAfterUpdate puts it back. See docs/10-updates.md.

// Texts shown to the user.
const (
	shareStoppedText  = "Your screen share stopped during the update."
	musicStoppedText  = "Music stopped during the update."
	shareResumedToast = "Screen share resumed"
	musicResumedToast = "Music resumed"
)

// Timings of the restore. After the update the room may take a while to come
// back (a host restarting), so waiting for the connection is generous; once
// connected the host's permissions arrive within moments, so waiting for them
// is short.
var (
	resumeConnectWait = 60 * time.Second
	resumeReadyWait   = 10 * time.Second
	resumeStep        = 50 * time.Millisecond
)

// ResumeEventKind tells what the UI is asked to do for a restored state.
type ResumeEventKind int

// Kinds of ResumeEvent.
const (
	// ResumeToast: show Text briefly.
	ResumeToast ResumeEventKind = iota
	// ResumeViewer: the share of user UID (called Name) is being watched again
	// (Watch was called); the UI opens the viewer window as if the user had
	// clicked Watch.
	ResumeViewer
)

// ResumeEvent is something the UI does after an update restart.
type ResumeEvent struct {
	Kind ResumeEventKind
	Text string
	UID  uint8
	Name string
}

const maxResumeEvents = 16

type resumeEvents struct {
	mu sync.Mutex
	q  []ResumeEvent
}

func (e *Engine) pushResumeEvent(ev ResumeEvent) {
	e.rev.mu.Lock()
	if len(e.rev.q) < maxResumeEvents {
		e.rev.q = append(e.rev.q, ev)
	}
	e.rev.mu.Unlock()
	e.notify()
}

// TakeResumeEvents returns the events raised since the last call. The UI calls
// it on every change notification.
func (e *Engine) TakeResumeEvents() []ResumeEvent {
	e.rev.mu.Lock()
	defer e.rev.mu.Unlock()
	q := e.rev.q
	e.rev.q = nil
	return q
}

func (e *Engine) prober() Prober {
	if e.opt.Prober != nil {
		return e.opt.Prober
	}
	return systemProber{}
}

// selfState captures the state to carry over a restart.
func (e *Engine) selfState() resume.SelfState {
	s := resume.SelfState{Muted: e.muted.Load(), Deafened: e.deaf.Load()}
	pr := e.prober()

	e.sh.mu.Lock()
	sh, run := e.sh.sharer, e.sh.run
	names := make([]string, 0, len(e.sh.viewers))
	for _, v := range e.sh.viewers {
		names = append(names, v.name)
	}
	e.sh.mu.Unlock()
	slices.Sort(names)
	s.Watching = names

	if sh != nil && sh.Stats().Active {
		if t, ok := pr.DescribeShare(run.src); ok {
			t.Quality, t.Cursor, t.Paused = run.quality, run.cursor, sh.Paused()
			c := e.cfg.Get()
			t.Sound, t.HideApp = c.ShareAudio, c.ShareHideApp
			s.Share = &t
		} else {
			s.ShareLost = true
		}
	}

	e.mus.mu.Lock()
	playing, pid, q := e.mus.player != nil, e.mus.pid, e.mus.quality
	e.mus.mu.Unlock()
	if playing {
		if image, created, ok := pr.Process(pid); ok {
			s.Music = &resume.MusicState{PID: pid, Image: image, ProcStart: created, Quality: string(q)}
		} else {
			s.MusicLost = true
		}
	}
	return s
}

// applySelfMute puts mute and deafen back before the session exists, so not a
// single frame of voice can leave while it should not. An unreadable self
// state keeps the user muted: the safe side.
func (e *Engine) applySelfMute(self *resume.SelfState, err error) {
	switch {
	case err != nil:
		e.muted.Store(true)
	case self != nil:
		e.muted.Store(self.Muted)
		e.deaf.Store(self.Deafened)
	}
	e.notify()
}

// needsRestore tells whether there is more to do than mute and deafen.
func needsRestore(s *resume.SelfState) bool {
	return s != nil && (s.Share != nil || s.Music != nil || len(s.Watching) > 0 ||
		s.ShareRejected || s.MusicRejected || s.ShareLost || s.MusicLost)
}

// restoreSelf runs in the background after the session was started: it waits
// for the room, then restores the watches, the music and the share, in this
// order. It ends quietly when the session ends.
func (e *Engine) restoreSelf(sess *client.Session, s *resume.SelfState) {
	alive := func() bool { return e.cur.Load() == sess }
	if !e.waitFor(alive, func() bool { return sess.State() == client.StateConnected }, resumeConnectWait) {
		return
	}
	deadline := time.Now().Add(resumeReadyWait)
	e.restoreWatches(sess, s.Watching, deadline, alive)
	if s.Music != nil || s.MusicRejected || s.MusicLost {
		e.restoreMusic(s, deadline, alive)
	}
	if s.Share != nil || s.ShareRejected || s.ShareLost {
		e.restoreShare(s, deadline, alive)
	}
}

// waitFor polls cond until it holds (true), the session is gone or the time is
// up (false).
func (e *Engine) waitFor(alive, cond func() bool, d time.Duration) bool {
	end := time.Now().Add(d)
	for {
		if !alive() {
			return false
		}
		if cond() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(resumeStep)
	}
}

func (e *Engine) restoreWatches(sess *client.Session, names []string, deadline time.Time, alive func() bool) {
	pending := slices.Clone(names)
	for len(pending) > 0 && alive() {
		st := sess.Status()
		left := pending[:0]
		for _, n := range pending {
			uid, ok := sharerNamed(st, n)
			if !ok {
				left = append(left, n) // not there yet (or not sharing yet)
				continue
			}
			switch err := e.Watch(uid, true); {
			case err == nil:
				e.pushResumeEvent(ResumeEvent{Kind: ResumeViewer, UID: uid, Name: n})
			case errors.Is(err, ErrTooManyViewers), errors.Is(err, ErrNoSuchUser):
			default:
				left = append(left, n)
			}
		}
		pending = left
		if len(pending) == 0 || time.Now().After(deadline) {
			return
		}
		time.Sleep(resumeStep)
	}
}

// sharerNamed finds the user called name (not this user) who shares now.
func sharerNamed(st client.Status, name string) (uint8, bool) {
	for _, u := range st.Roster {
		if u.Name == name && u.ID != st.UserID && u.Flags&proto.FlagSharing != 0 {
			return u.ID, true
		}
	}
	return 0, false
}

// retryable errors: the room's permissions have not arrived yet.
func notReadyYet(err error) bool {
	return errors.Is(err, ErrShareUnsupported) || errors.Is(err, ErrMusicUnsupported) || errors.Is(err, ErrNotInRoom)
}

func (e *Engine) restoreMusic(s *resume.SelfState, deadline time.Time, alive func() bool) {
	fail := func(why string) {
		e.mus.mu.Lock()
		e.mus.endText = strings.TrimSpace(musicStoppedText + " " + why)
		e.mus.mu.Unlock()
		e.notify()
	}
	m := s.Music
	if m == nil {
		fail("")
		return
	}
	image, created, ok := e.prober().Process(m.PID)
	if !ok || created != m.ProcStart || !strings.EqualFold(image, m.Image) {
		fail("")
		return
	}
	q := config.MusicQuality(m.Quality)
	if !q.Valid() {
		q = e.cfg.Get().MusicQuality
	}
	for {
		err := e.startMusic(m.PID, q)
		switch {
		case err == nil:
			e.pushResumeEvent(ResumeEvent{Kind: ResumeToast, Text: musicResumedToast})
			return
		case errors.Is(err, ErrAlreadyPlayingMusic):
			return // the user started it again by hand
		case notReadyYet(err) && time.Now().Before(deadline) && alive():
			time.Sleep(resumeStep)
			continue
		case !alive():
			return
		}
		fail(whyText(err))
		return
	}
}

func (e *Engine) restoreShare(s *resume.SelfState, deadline time.Time, alive func() bool) {
	fail := func(why string) {
		e.sh.mu.Lock()
		e.sh.endText = strings.TrimSpace(shareStoppedText + " " + why)
		e.sh.mu.Unlock()
		e.notify()
	}
	t := s.Share
	if t == nil {
		fail("")
		return
	}
	for {
		// Proved again on every try: the window may have gone meanwhile.
		srcID, ok := e.prober().ResolveShare(*t)
		if !ok {
			fail("")
			return
		}
		err := e.startShare(srcID, t.Quality, t.Cursor, t.Paused)
		switch {
		case err == nil:
			e.pushResumeEvent(ResumeEvent{Kind: ResumeToast, Text: shareResumedToast})
			return
		case errors.Is(err, ErrAlreadySharing):
			return // the user started it again by hand
		case notReadyYet(err) && time.Now().Before(deadline) && alive():
			time.Sleep(resumeStep)
			continue
		case !alive():
			return
		}
		fail(whyText(err))
		return
	}
}

// whyText is the reason to add to a "stopped during the update" notice.
func whyText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
