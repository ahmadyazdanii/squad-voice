package server

import (
	"encoding/binary"
	"net/netip"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/udpsock"
)

// reader owns one socket's receive loop and the scratch buffers used to
// forward from it, so the forwarding path allocates nothing.
type reader struct {
	s    *Server
	conn udpsock.PacketConn
	out  []byte // plaintext being forwarded
	dg   []byte // sealed datagram
}

func (r *reader) loop() {
	buf := make([]byte, udpsock.ReadBufSize) // an oversized datagram is an ordinary drop, never a read error
	var re udpsock.ReadErrors
	for {
		n, from, err := r.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if r.s.stopped.Load() || re.Handle(err) {
				return
			}
			continue
		}
		re.OK()
		r.s.meter.Received(from.Addr(), n)
		r.handle(buf[:n], from)
	}
}

// handle processes one datagram. It never replies to anything that does not
// authenticate.
func (r *reader) handle(d []byte, from netip.AddrPort) {
	if len(d) == 0 || len(d) > proto.MaxDatagram {
		return
	}
	from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	switch d[0] {
	case proto.TypeData:
		r.data(d, from)
	case proto.TypeInit:
		if r.s.rel == nil && len(d) >= 8 && binary.BigEndian.Uint32(d[4:]) == 0x2112A442 && r.s.stun.Handle(from, d) {
			return
		}
		r.init(d, from)
	default:
		if r.s.rel == nil && len(d) >= 20 {
			r.s.stun.Handle(from, d)
		}
	}
}

func (r *reader) init(d []byte, from netip.AddrPort) {
	s := r.s
	now := time.Now()
	if !proto.CheckInitMAC1(&s.mac1, d) {
		// An app of another protocol version that knows this host's key (its mac1
		// is valid) is told to update, with one datagram far smaller than its
		// Init. It has no cookie to show, so it is charged to the bucket of Inits
		// that did not prove their address. Anything else gets no answer at all.
		if proto.CheckOtherVersionInit(&s.mac1, d) && s.lim.unprovenAllow(now) {
			var b [proto.UpdateRequiredLen]byte
			if out := proto.AppendUpdateRequired(b[:0], d); len(out) == proto.UpdateRequiredLen {
				if _, err := r.conn.WriteToUDPAddrPort(out, from); err == nil {
					s.meter.Sent(from.Addr(), len(out))
				}
			}
		}
		return
	}
	// The sender knows the host's key. Whether it can also receive at the address
	// it sends from is what mac2 shows. Everything below costs a few hashes at
	// most, no curve work, and keeps no state per source address.
	if s.cookies.CheckInitMAC2(from, d, now) {
		if !s.lim.allow(from.Addr(), now) || !s.workAllowed(true, now) {
			return
		}
	} else if !s.lim.unprovenAllow(now) || !s.workAllowed(false, now) {
		// Too many Inits from senders that did not prove their address: say so
		// with one small datagram (it carries the cookie to answer with), unless
		// the host has sent enough of these already.
		if s.lim.replyAllow(now) {
			var b [proto.CookieReplyLen]byte
			out := proto.AppendCookieReply(b[:0], proto.InitMAC1(d), s.cookies.Cookie(from, now))
			if _, err := r.conn.WriteToUDPAddrPort(out, from); err == nil {
				s.meter.Sent(from.Addr(), len(out))
			}
		}
		return
	}
	var job initJob
	copy(job.d[:], d)
	job.from, job.conn = from, r.conn
	select {
	case s.hsQ <- job:
	default: // queue full: shed load rather than delay voice
	}
}

// workAllowed charges an Init to the bound on the handshake work of all rooms of
// a relay, if there is one.
func (s *Server) workAllowed(proven bool, now time.Time) bool {
	return s.rel == nil || s.rel.cfg.Work == nil || s.rel.cfg.Work(proven, now)
}

func (r *reader) data(d []byte, from netip.AddrPort) {
	s := r.s
	sid, ok := proto.DatagramSessionID(d)
	if !ok {
		return
	}
	sc := s.lookup(sid)
	if sc == nil {
		return
	}
	pl, newest, err := sc.ps.Open(d[proto.DataHeaderLen:proto.DataHeaderLen], d)
	if err != nil {
		return
	}
	now := time.Now().UnixNano()
	sc.lastRecv.Store(now)
	if newest {
		if ep := sc.loc.Load(); ep.addr != from || ep.conn != r.conn {
			sc.roamed(&endpoint{addr: from, conn: r.conn})
			if sc.mode != proto.ModeManage { // its client sends no Ping to answer with
				r.roamNotice(sc, now)
			}
			s.qosNotify(sc)
		}
	}
	if !sc.confirmed.Load() {
		// The address is proven before confirm puts the session in the room, so
		// no one is ever in the room on an address that counts as unproven. A
		// session that confirm turns away is removed, proven or not.
		sc.confirmedAt(from)
		if !s.confirm(sc) {
			return
		}
	}
	if len(pl) == 0 {
		return
	}
	if t := s.cfg.Tap; t != nil {
		t(true, sc.uid, pl)
	}
	if sc.mode == proto.ModeManage {
		r.manageMsg(sc, pl, now)
		return
	}
	// Voice, video and viewer feedback have their own buckets; everything
	// else shares the control bucket.
	if t := pl[0]; !ownBucket(t) &&
		!sc.cl.allowAt(now, ctlRate, ctlBurst) {
		return // authenticated flood protection; lastRecv was already updated
	}
	switch pl[0] {
	case proto.MsgVoiceC2S:
		r.voice(sc, pl, now)
	case proto.MsgPing:
		r.ping(sc, pl, from)
	case proto.MsgShareState:
		r.shareState(sc, pl, now)
	case proto.MsgWatch:
		r.watch(sc, pl, now)
	case proto.MsgVideoC2S:
		r.s.meter.VideoReceived(from.Addr(), len(d)) // counted as video, whatever happens to it next
		r.video(sc, pl, now)
	case proto.MsgShareAudioC2S:
		r.s.meter.VideoReceived(from.Addr(), len(d)) // share traffic, whatever happens to it next
		r.shareAudio(sc, pl, now)
	case proto.MsgViewerFeedback:
		r.viewerFeedback(sc, pl, now)
	case proto.MsgPairC2S:
		r.pair(sc, pl, now)
	case proto.MsgMusicState:
		r.musicState(sc, pl, now)
	case proto.MsgMusicAudioC2S:
		r.s.meter.MusicReceived(from.Addr(), len(d))
		r.musicAudio(sc, pl, now)
	case proto.MsgMusicMeta:
		r.s.meter.MusicReceived(from.Addr(), len(d))
		r.musicMeta(sc, pl, now)
	case proto.MsgMusicNack:
		r.s.meter.MusicReceived(from.Addr(), len(d))
		r.musicNack(sc, pl, now)
	case proto.MsgBye:
		if reason, err := proto.ParseBye(pl); err == nil {
			s.leave(sc, reason)
		}
	default:
		if s.rel != nil && relaywire.IsOwnerMsg(pl[0]) {
			r.relayOwnerMsg(sc, pl, now)
		}
	}
}

func (r *reader) voice(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted || sc.srvMuted.Load() {
		return
	}
	v, err := proto.ParseVoiceC2S(pl)
	if err != nil {
		return
	}
	sc.upJit.observe(v.Seq, v.Flags&1 != 0, now)
	if !sc.vl.allow(now) {
		return
	}
	r.out = proto.AppendVoiceS2C(r.out[:0], sc.uid, v)
	tap := r.s.cfg.Tap
	for _, rc := range *r.s.room.Load() {
		if rc == sc || rc.deaf.Load() {
			continue
		}
		ep := rc.loc.Load()
		if tap != nil {
			tap(false, rc.uid, r.out)
		}
		if r.s.egress != nil && !r.s.egress.allow(len(r.out)+proto.DataHeaderLen+proto.TagLen, egressVoice) {
			continue // over the relay's total bandwidth cap
		}
		dg, err := rc.ps.AppendData(r.dg[:0], r.out)
		if err != nil {
			continue
		}
		if _, err := ep.conn.WriteToUDPAddrPort(dg, ep.addr); err == nil {
			r.s.meter.Sent(ep.addr.Addr(), len(dg))
		}
	}
}

func (r *reader) ping(sc *sess, pl []byte, from netip.AddrPort) {
	p, err := proto.ParsePing(pl)
	if err != nil {
		return
	}
	sc.echoed(from, p.Echo)
	muted := p.State&proto.PingMuted != 0
	deaf := p.State&proto.PingDeafened != 0
	changed := sc.muted.Swap(muted) != muted
	changed = sc.deaf.Swap(deaf) != deaf || changed
	sc.rttMs.Store(uint32(p.RTTMs))
	sc.musicListen.Store(p.State&proto.PingMusic != 0)
	if p.State&proto.PingLinkLoss != 0 {
		sc.setDownLoss(int(p.LossPercent))
	} else {
		sc.setDownLoss(-1)
	}
	if changed && sc.state.Load() == stAdmitted {
		r.s.kickMaintenance()
	}
	r.out = proto.AppendPong(r.out[:0], p.TimestampMs, sc.token())
	ep := sc.loc.Load()
	if dg, err := sc.ps.AppendData(r.dg[:0], r.out); err == nil {
		if _, err := ep.conn.WriteToUDPAddrPort(dg, ep.addr); err == nil {
			r.s.meter.Sent(ep.addr.Addr(), len(dg))
		}
	}
}

// ownBucket reports whether a payload type has a rate limiter of its own, so
// it does not draw from the control bucket.
func ownBucket(t byte) bool {
	switch t {
	case proto.MsgVoiceC2S, proto.MsgVideoC2S, proto.MsgShareAudioC2S, proto.MsgViewerFeedback,
		proto.MsgMusicAudioC2S, proto.MsgMusicMeta, proto.MsgMusicNack, proto.MsgMusicState, proto.MsgPairC2S:
		return true
	}
	// Relay owner messages have a bucket of their own (and are dropped before
	// it is used unless they come from the owner or a claimer).
	return relaywire.IsOwnerMsg(t)
}
