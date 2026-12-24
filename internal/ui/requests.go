package ui

import (
	"errors"
	"slices"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

// The top of the room list: notices (connection, audio, end reasons) and, for
// the owner, the join requests of all their rooms. The requests also show on the
// home screen and on the pages about where the room lives.

type reqRow struct {
	once, remember, deny widget.Clickable
	// req is the request the buttons were drawn for: a decision is about exactly
	// that one.
	req engine.JoinRequest
}

type busyRequest struct {
	req  engine.JoinRequest
	deny bool
}

type failedRequest struct {
	req     engine.JoinRequest
	msg     string
	dismiss widget.Clickable
}

// reqState is the request cards. rows belongs to the UI goroutine; busy and
// failed are guarded by App.mu.
type reqState struct {
	rows   map[engine.RequestRef]*reqRow
	shown  engine.RequestRef // the card with buttons, and since when
	since  time.Time
	busy   []busyRequest
	failed []*failedRequest
}

// cardGuard is how long a card that just appeared takes no click: the second
// click of a double click on the card before it, or one meant for a button that
// the card pushed away, must not let somebody in.
const cardGuard = 700 * time.Millisecond

// queuedRequest is a request with what only the room on screen knows.
type queuedRequest struct {
	engine.JoinRequest
	fingerprint string
}

// roomNotices are the compact messages at the top of the list.
func (a *App) roomNotices(snap engine.Snapshot) []W {
	var items []W
	add := func(ic iconID, col colorNRGBA, msg string) {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D { return a.notice(gtx, ic, col, msg, nil) })
		})
	}
	if snap.Phase == engine.PhaseReconnecting && !snap.HostUpdating {
		add(icWarning, colWarn, "Connection lost. Reconnecting…")
	}
	if snap.AudioError != "" {
		add(icWarning, colBad, snap.AudioError)
	}
	if snap.Self.ServerMuted {
		add(icBlock, colWarn, "The host has muted you.")
	}
	if snap.OwnerAway {
		add(icInfo, colSub, "This room is open without its owner. New people can join only when they are back.")
	}
	if snap.HostUpdating {
		add(icInfo, colWarn, "Host is updating — reconnecting…")
	}
	if w := a.roomUpdateNotice(snap); w != nil {
		items = append(items, w)
	}
	if snap.MyShare.EndReason != "" && !snap.MyShare.Active {
		items = append(items, a.shareEndBanner(snap))
	}
	if snap.Music.EndReason != "" && !snap.Music.Active {
		items = append(items, a.musicEndBanner(snap))
	}
	if e := a.cfg.SaveError(); e != "" {
		add(icError, colBad, "Settings could not be saved. "+e)
	}
	return items
}

// queue is who waits in the owner's rooms, longest first. For the room on screen
// the snapshot says who still waits, and knows the device fingerprint.
func (a *App) queue(snap engine.Snapshot) []queuedRequest {
	var out []queuedRequest
	for _, r := range a.requests() {
		q := queuedRequest{JoinRequest: r}
		if r.Here {
			if snap.Host == nil {
				continue
			}
			i := slices.IndexFunc(snap.Host.Pending, func(p server.PendingInfo) bool { return p.ID == r.Ref.ID && p.Key == r.Ref.Key })
			if i < 0 {
				continue
			}
			q.fingerprint = snap.Host.Pending[i].Fingerprint
		}
		out = append(out, q)
	}
	return out
}

// badge is the number on the crown: the people who wait in any of the owner's
// rooms.
func (a *App) badge(snap engine.Snapshot) int {
	if !snap.Hosting {
		return 0
	}
	n := hostBadge(snap)
	for _, r := range a.requests() {
		if !r.Here {
			n++
		}
	}
	return n
}

// requestCards are the cards of the people who wait to be let in: one to answer
// (the others queue behind it), and those whose answer is still under way. Allow
// remembers the device, Allow once lets the person in until they leave: after a
// Leave (or more than two minutes of absence) they need a new invite, and a new
// approval.
func (a *App) requestCards(gtx C, snap engine.Snapshot) []W {
	st := &a.reqUI
	q := a.queue(snap)
	for ref, row := range st.rows {
		remember, once, deny := row.remember.Clicked(gtx), row.once.Clicked(gtx), row.deny.Clicked(gtx)
		if ref != st.shown || gtx.Now.Sub(st.since) < cardGuard {
			continue // the click was meant for what was there before
		}
		switch {
		case deny:
			a.decide(row.req, false, true)
		case once:
			a.decide(row.req, false, false)
		case remember:
			a.decide(row.req, true, false)
		}
	}
	a.mu.Lock()
	st.failed = slices.DeleteFunc(st.failed, func(f *failedRequest) bool { return f.dismiss.Clicked(gtx) })
	busy := slices.Clone(st.busy)
	failed := slices.Clone(st.failed)
	a.mu.Unlock()

	isBusy := func(ref engine.RequestRef) bool {
		return slices.ContainsFunc(busy, func(b busyRequest) bool { return b.req.Ref == ref })
	}
	var next *queuedRequest
	more := 0
	queued := map[engine.RequestRef]bool{}
	for i := range q {
		queued[q[i].Ref] = true
		switch {
		case isBusy(q[i].Ref):
		case next == nil:
			next = &q[i]
		default:
			more++
		}
	}
	for ref := range st.rows {
		if !queued[ref] {
			delete(st.rows, ref)
		}
	}

	var items []W
	add := func(w W) {
		items = append(items, func(gtx C) D { return layout.Inset{Bottom: cardGap}.Layout(gtx, w) })
	}
	for _, f := range failed {
		if next != nil && f.req.Ref == next.Ref {
			continue // said on the card
		}
		msg := a.requestRoom(f.req) + ", " + ltr(f.req.Name) + ": " + f.msg
		add(func(gtx C) D {
			return a.noticeRow(gtx, notice{ic: icError, col: colBad, msg: msg, dismiss: true}, &f.dismiss)
		})
	}
	for _, b := range busy {
		doing := "Letting them in. This can take up to 45 seconds."
		if b.deny {
			doing = "Refusing…"
		}
		c := card{title: a.requestTitle(b.req), req: queuedRequest{JoinRequest: b.req}, doing: doing}
		for _, p := range q {
			if p.Ref == b.req.Ref {
				c.req = p
			}
		}
		add(func(gtx C) D { return a.requestCard(gtx, c) })
	}
	if next == nil {
		st.shown = engine.RequestRef{}
	} else {
		row := st.rows[next.Ref]
		if row == nil {
			row = &reqRow{}
			st.rows[next.Ref] = row
		}
		row.req = next.JoinRequest
		if st.shown != next.Ref {
			st.shown, st.since = next.Ref, gtx.Now
		}
		c := card{title: a.requestTitle(next.JoinRequest), req: *next, more: more, row: row}
		for _, f := range failed {
			if f.req.Ref == next.Ref {
				c.err = f.msg
			}
		}
		add(func(gtx C) D { return a.requestCard(gtx, c) })
	}
	return items
}

// decide answers one request off the UI goroutine: the answer can wait for the
// relay and for the person.
func (a *App) decide(r engine.JoinRequest, remember, deny bool) {
	st := &a.reqUI
	a.mu.Lock()
	if slices.ContainsFunc(st.busy, func(b busyRequest) bool { return b.req.Ref == r.Ref }) {
		a.mu.Unlock()
		return
	}
	st.busy = append(st.busy, busyRequest{r, deny})
	st.failed = slices.DeleteFunc(st.failed, func(f *failedRequest) bool { return f.req.Ref == r.Ref })
	a.mu.Unlock()
	a.invalidate()
	go func() {
		var err error
		if deny {
			err = a.be.DenyRequest(r.Ref)
		} else {
			err = a.be.Approve(r.Ref, remember)
		}
		a.refreshData() // before the buttons come back
		a.mu.Lock()
		st.busy = slices.DeleteFunc(st.busy, func(b busyRequest) bool { return b.req.Ref == r.Ref })
		// ErrNotFound only means the person left while the owner clicked.
		if err != nil && !errors.Is(err, server.ErrNotFound) {
			st.failed = append(st.failed, &failedRequest{req: r, msg: err.Error()})
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

// requestRoom names the room of a request.
func (a *App) requestRoom(r engine.JoinRequest) string {
	if r.RoomName == "" {
		return "This room" // the room on this PC, which the owner is in
	}
	return a.displayName(r.Ref.Relay, r.Ref.Room, r.RoomName)
}

// requestTitle says who wants to join which room.
func (a *App) requestTitle(r engine.JoinRequest) string {
	if r.RoomName == "" {
		return ltr(r.Name) + " wants to join this room"
	}
	return ltr(r.Name) + " wants to join " + a.requestRoom(r)
}

// card is one request card: with buttons (row), or saying what is under way.
type card struct {
	title string
	req   queuedRequest
	more  int
	row   *reqRow
	doing string
	err   string
}

// requestCard is the amber card of one join request.
func (a *App) requestCard(gtx C, c card) D {
	amber := mix(colPanel, colWarn, 0.10)
	line := func(ic iconID, col colorNRGBA, msg string) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			if msg == "" {
				return D{}
			}
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 16, col) }),
					layout.Rigid(spx(6).Layout),
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, msg, 12.5, col) }),
				)
			})
		})
	}
	dup := ""
	switch {
	case c.req.DuplicateName && c.req.Here:
		dup = "Someone here already has this name."
	case c.req.DuplicateName:
		dup = "Someone in that room already has this name."
	}
	return outlined(gtx, amber, mix(colPanel, colWarn, 0.55), 14, 14, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.avatarOn(gtx, c.req.Name, 38, false, amber) }),
					layout.Rigid(spx(12).Layout),
					layout.Flexed(1, func(gtx C) D {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							// Never cut: the room's name is at the end.
							layout.Rigid(func(gtx C) D { return a.label(gtx, c.title, 15, colText, bold) }),
							layout.Rigid(func(gtx C) D {
								return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx C) D { return a.label(gtx, "Safety code", 12, colSub, oneLine) }),
									layout.Rigid(spx(8).Layout),
									layout.Rigid(func(gtx C) D { return a.label(gtx, c.req.SafetyCode, 15, colWarn, bold, mono, oneLine) }),
								)
							}),
						)
					}),
				)
			}),
			line(icWarning, colWarn, dup),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					return a.label(gtx, "Ask them to read their code over a call or message. If it differs, deny.", 12, colSub)
				})
			}),
			layout.Rigid(func(gtx C) D {
				if c.req.fingerprint == "" {
					return D{}
				}
				return layout.Inset{Top: 3}.Layout(gtx, func(gtx C) D {
					return a.label(gtx, "Device fingerprint "+c.req.fingerprint, 11, colDim, oneLine)
				})
			}),
			line(icError, colBad, c.err),
			layout.Rigid(sp(12).Layout),
			layout.Rigid(func(gtx C) D {
				if c.row == nil {
					return a.label(gtx, c.doing, 13, colText, bold)
				}
				return layout.Flex{}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.compactButton(gtx, &c.row.remember, "Allow", btnGood) }),
					layout.Rigid(spx(6).Layout),
					layout.Flexed(1, func(gtx C) D { return a.compactButton(gtx, &c.row.once, "Allow once", btnSecondary) }),
					layout.Rigid(spx(6).Layout),
					layout.Flexed(1, func(gtx C) D { return a.compactButton(gtx, &c.row.deny, "Deny", btnDeny) }),
				)
			}),
			layout.Rigid(func(gtx C) D {
				if c.more == 0 {
					return D{}
				}
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D { return a.label(gtx, "+"+strconvI(c.more)+" more waiting", 12, colSub) })
			}),
		)
	})
}
