package client

import (
	"bytes"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/qos"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/udpsock"
)

type sock struct {
	conn udpsock.PacketConn
	v6   bool
	port uint16 // local port: a host's cookie is made for it
}

func newSock(c udpsock.PacketConn, v6 bool) *sock {
	sk := &sock{conn: c, v6: v6}
	sk.port = c.LocalAddrPort().Port()
	return sk
}

type endpoint struct {
	addr netip.AddrPort
	sock *sock
}

type endSignal struct {
	reason Reason
	// lost: the link is gone but the session goes on (a relay that stopped).
	lost bool
}

// link is one connection attempt: its own sockets, handshake, and transport
// session. A reconnect always builds a new link (new socket, new keys).
type link struct {
	s     *Session
	socks []*sock
	cands []netip.AddrPort
	wg    sync.WaitGroup

	init   *proto.Initiator
	finMu  sync.Mutex
	ps     atomic.Pointer[proto.Session]
	server atomic.Pointer[endpoint]
	ready  chan struct{} // closed once the Response is accepted
	ended  chan endSignal

	lastRecv atomic.Int64
	// token is the newest roaming token a Pong carried; Pings echo it.
	token atomic.Uint64

	sendMu sync.Mutex
	pbuf   [proto.MaxDatagram]byte
	dbuf   [proto.MaxDatagram]byte

	rosterTmp []proto.RosterEntry // read goroutine only

	// Pong handling (read goroutine only).
	havePong  bool
	lastPong  uint64
	rttSmooth float64

	qos *qos.Manager
}

func (s *Session) newLink(cands []netip.AddrPort, init *proto.Initiator) (*link, error) {
	l := &link{s: s, cands: cands, init: init, ready: make(chan struct{}), ended: make(chan endSignal, 1), qos: qos.New()}
	var want4, want6 bool
	for _, c := range cands {
		if c.Addr().Is4() {
			want4 = true
		} else {
			want6 = true
		}
	}
	if want4 {
		if a, err := netip.ParseAddrPort(s.cfg.Bind4); err == nil {
			if c, err := udpsock.Or(s.cfg.Network).Listen("udp4", a); err == nil {
				l.socks = append(l.socks, newSock(c, false))
			}
		}
	}
	if want6 {
		if c, err := udpsock.Or(s.cfg.Network).Listen("udp6", netip.AddrPortFrom(netip.IPv6Unspecified(), 0)); err == nil {
			l.socks = append(l.socks, newSock(c, true))
		}
	}
	if len(l.socks) == 0 {
		return nil, net.ErrClosed
	}
	for _, sk := range l.socks {
		l.wg.Add(1)
		go func() { defer l.wg.Done(); l.readLoop(sk) }()
	}
	return l, nil
}

func (l *link) close() {
	l.qos.Close() // before the sockets: it removes the flows that refer to them
	for _, sk := range l.socks {
		sk.conn.Close()
	}
	l.wg.Wait()
}

// dropOthers closes the sockets that did not win the race.
func (l *link) dropOthers(keep *sock) {
	for _, sk := range l.socks {
		if sk != keep {
			sk.conn.Close()
		}
	}
}

func (l *link) sendInit() {
	for _, c := range l.cands {
		for _, sk := range l.socks {
			if sk.v6 == c.Addr().Is6() {
				l.sendInitTo(sk, c)
			}
		}
	}
}

// sendInitTo sends the Init to one candidate, with the cookie that candidate
// gave this socket (and that is still valid) in mac2.
func (l *link) sendInitTo(sk *sock, c netip.AddrPort) {
	d := l.init.Datagram()
	if ck, ok := l.s.cookies.Get(c, sk.port, time.Now()); ok {
		d = l.init.DatagramWithCookie(ck)
	}
	if _, err := sk.conn.WriteToUDPAddrPort(d, c); err == nil {
		l.s.cfg.Meter.Sent(c.Addr(), len(d))
	}
}

func (l *link) isCandidate(a netip.AddrPort) bool {
	for _, c := range l.cands {
		if c == a {
			return true
		}
	}
	return false
}

func (l *link) readLoop(sk *sock) {
	buf := make([]byte, udpsock.ReadBufSize) // an oversized datagram is an ordinary drop, never a read error
	var re udpsock.ReadErrors
	for {
		n, from, err := sk.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if l.s.ctx.Err() != nil || re.Handle(err) {
				return
			}
			continue
		}
		re.OK()
		l.s.cfg.Meter.Received(from.Addr(), n)
		if n == 0 || n > proto.MaxDatagram {
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		l.handle(sk, from, buf[:n])
	}
}

func (l *link) handle(sk *sock, from netip.AddrPort, d []byte) {
	ps := l.ps.Load()
	if ps == nil {
		if l.isCandidate(from) {
			switch d[0] {
			case proto.TypeResponse:
				l.accept(sk, from, d)
			case proto.TypeCookieReply:
				// The host is busy and wants proof that we can receive where we send
				// from. Only its answer to our own current Init counts (it echoes our
				// mac1), and only from the address we sent to. We repeat the Init at once
				// with mac2, once for each new cookie: a reply that brings the cookie we
				// already use does nothing, so replies cannot make us loop.
				if ck, ok := l.init.AcceptCookieReply(d); ok && l.s.cookies.Put(from, sk.port, ck, time.Now()) {
					l.sendInitTo(sk, from)
				}
			case proto.TypeUpdateRequired:
				// The host speaks another protocol version. Only the answer to
				// our own Init counts (it echoes our ephemeral key prefix).
				if l.init.IsUpdateRequired(d) {
					l.end(ReasonUpdateRequired)
				}
			}
		}
		return
	}
	ep := l.server.Load()
	if ep.sock != sk || ep.addr != from || d[0] != proto.TypeData {
		return // only the chosen server's address is trusted
	}
	pl, _, err := ps.Open(d[proto.DataHeaderLen:proto.DataHeaderLen], d)
	if err != nil {
		return
	}
	now := time.Now().UnixNano()
	l.lastRecv.Store(now)
	if len(pl) == 0 {
		return
	}
	s := l.s
	m := s.mp.Load()
	if m == nil {
		return
	}
	switch pl[0] {
	case proto.MsgVoiceS2C:
		uid, v, err := proto.ParseVoiceS2C(pl)
		if err != nil {
			return
		}
		opus, ok := m.open(uid, e2e.StreamVoice, v.Epoch, aadVoice(v.Epoch, v.Seq, v.Flags), v.Sealed)
		if !ok || len(opus) == 0 || len(opus) > proto.MaxOpus {
			return
		}
		if f := s.cfg.OnVoice; f != nil {
			f(uid, v.Seq, v.Flags, opus)
		}
	case proto.MsgVideoS2C:
		sharer, w, err := proto.ParseVideoWireS2C(pl)
		if err != nil {
			return
		}
		if d := s.cfg.DropIn; d != nil && d() {
			return
		}
		s.videoDown.Add(uint64(len(d) + udpsock.Overhead(from.Addr())))
		s.cfg.Meter.VideoReceived(from.Addr(), len(d))
		pt, ok := m.open(sharer, e2e.StreamShareVideo, w.KeyEpoch, aadVideo(w.KeyEpoch, w.Stream, w.Seq), w.Sealed)
		if !ok {
			return
		}
		h, data, err := proto.ParseVideoInner(w, pt)
		if err != nil {
			return
		}
		if f := s.cfg.OnVideo; f != nil {
			f(sharer, h, data)
		}
	case proto.MsgShareAudioS2C:
		sharer, w, err := proto.ParseShareAudioWireS2C(pl)
		if err != nil {
			return
		}
		if d := s.cfg.DropIn; d != nil && d() {
			return
		}
		s.videoDown.Add(uint64(len(d) + udpsock.Overhead(from.Addr()))) // share traffic, like video
		s.cfg.Meter.VideoReceived(from.Addr(), len(d))
		pt, ok := m.open(sharer, e2e.StreamShareAudio, w.KeyEpoch, aadShareAudio(w.KeyEpoch, w.Stream), w.Sealed)
		if !ok {
			return
		}
		h, opus, err := proto.ParseShareAudioInner(w, pt)
		if err != nil {
			return
		}
		if f := s.cfg.OnShareAudio; f != nil {
			f(sharer, h, opus)
		}
	case proto.MsgMusicAudioS2C:
		player, w, err := proto.ParseMusicAudioWireS2C(pl)
		if err != nil {
			return
		}
		if d := s.cfg.DropIn; d != nil && d() {
			return
		}
		s.countMusicIn(from.Addr(), len(d))
		pt, ok := m.open(player, e2e.StreamMusic, w.KeyEpoch, aadMusicAudio(w.KeyEpoch, w.Epoch, w.Seq), w.Sealed)
		if !ok {
			return
		}
		h, opus, err := proto.ParseMusicAudioInner(w, pt)
		if err != nil {
			return
		}
		if f := s.cfg.OnMusicAudio; f != nil {
			f(player, h, opus)
		}
	case proto.MsgMusicInfo:
		if wi, err := proto.ParseMusicInfoWire(pl); err == nil {
			if f := s.cfg.OnMusicInfo; f != nil {
				f(m.openMusicInfo(wi))
			}
		}
	case proto.MsgMusicMetaS2C:
		if player, mw, err := proto.ParseMusicMetaWireS2C(pl); err == nil {
			s.countMusicIn(from.Addr(), len(d))
			pt, ok := m.open(player, e2e.StreamTrackData, mw.KeyEpoch, aadMeta(mw), mw.Sealed)
			if !ok {
				return
			}
			meta, err := proto.ParseMetaInner(mw, pt)
			if err != nil {
				return
			}
			if f := s.cfg.OnMusicMeta; f != nil {
				f(meta)
			}
		}
	case proto.MsgPairS2C:
		if from, op, err := proto.ParsePairS2C(pl); err == nil {
			m.onPair(from, op)
		}
	case proto.MsgMusicNack:
		var sq [proto.MaxMusicNacks]uint16
		if n, err := proto.ParseMusicNack(pl, sq[:0]); err == nil {
			s.countMusicIn(from.Addr(), len(d))
			if f := s.cfg.OnMusicNack; f != nil {
				f(n)
			}
		}
	case proto.MsgSharerFeedback:
		var nk [proto.MaxNacks]uint16
		if fb, err := proto.ParseSharerFeedback(pl, nk[:0]); err == nil {
			if f := s.cfg.OnSharerFeedback; f != nil {
				f(fb)
			}
		}
	case proto.MsgCaps:
		if c, err := proto.ParseCaps(pl); err == nil {
			l.applyCaps(c)
		}
	case proto.MsgPong:
		if ts, tok, err := proto.ParsePong(pl); err == nil {
			if ts != 0 { // zero: the forwarder's notice of a new address, no answer to a Ping
				l.pong(ts, s.nowMs())
			}
			// A new token means the forwarder sees us at a new address: show it that we
			// receive here (it sends no screen share until we do), at once and not at
			// the next ping, so a share is interrupted for about one round trip.
			if old := l.token.Swap(binary.BigEndian.Uint64(tok[:])); old != binary.BigEndian.Uint64(tok[:]) {
				l.sendPing()
			}
		}
	case proto.MsgLinkStats:
		// Added after v1.0.0; v1.0.0 clients ignore it like any unknown type.
		if ls, err := proto.ParseLinkStats(pl); err == nil {
			l.linkStats(ls)
		}
	case proto.MsgRoster:
		rev, users, err := proto.ParseRoster(pl, l.rosterTmp)
		if err != nil {
			return
		}
		l.rosterTmp = users
		s.applyRoster(rev, users)
	case proto.MsgStatus:
		if st, host, err := proto.ParseStatus(pl); err == nil {
			m.onStatus(host)
			l.applyStatus(st)
		}
	case proto.MsgBye:
		if r, err := proto.ParseBye(pl); err == nil {
			if r == proto.ByeRelayStopped && s.tgt.relay {
				l.lose()
				return
			}
			l.end(byeReason(r))
		}
	case proto.MsgHostRestarting:
		// The host restarts for an update and brings the room back: keep
		// reconnecting for that long instead of giving up.
		s.noteHostRestarting(pl)
	default:
		if f := s.cfg.OnControl; f != nil && relaywire.IsRelayMsg(pl[0]) {
			f(pl)
		}
	}
}

// noteHostRestarting records a HostRestarting announcement.
func (s *Session) noteHostRestarting(pl []byte) {
	if sec, err := proto.ParseHostRestarting(pl); err == nil {
		s.restartUntil.Store(time.Now().Add(time.Duration(sec) * time.Second).UnixNano())
		s.notify()
	}
}

// rttGain is the weight of a new RTT sample in the smoothed value.
const rttGain = 0.25

// pong handles a Pong that echoes ping timestamp ts at local time cur (both
// ms on the session clock). A duplicate or out-of-order Pong (not newer than
// the last one used) is ignored; otherwise its round trip updates an
// exponentially weighted average, so one Wi-Fi spike does not make the shown
// ping jump.
func (l *link) pong(ts, cur uint64) {
	if ts > cur || (l.havePong && ts <= l.lastPong) {
		return
	}
	first := !l.havePong
	l.havePong, l.lastPong = true, ts
	sample := float64(cur - ts)
	if first {
		l.rttSmooth = sample
	} else {
		l.rttSmooth += (sample - l.rttSmooth) * rttGain
	}
	ms := int64(l.rttSmooth + 0.5)
	if l.s.rttMs.Swap(ms) != ms {
		l.s.notify()
	}
}

// linkStats stores the server's view of this client's uplink.
func (l *link) linkStats(ls proto.LinkStats) {
	s := l.s
	loss := int32(0)
	if ls.LossPercent != proto.LinkLossUnknown {
		loss = int32(min(ls.LossPercent, 100)) + 1
	}
	jit := int32(ls.JitterMs)
	changed := s.upLoss.Swap(loss) != loss
	changed = s.upJitter.Swap(jit) != jit || changed
	if changed {
		s.notify()
	}
}

// applyCaps stores the server's sharing Caps and tells the owner.
func (l *link) applyCaps(c proto.Caps) {
	s := l.s
	old := s.caps.Swap(&c)
	if f := s.cfg.OnCaps; f != nil {
		f(c)
	}
	if old == nil || *old != c {
		s.notify()
	}
}

func byeReason(r byte) Reason {
	switch r {
	case proto.ByeKicked:
		return ReasonKicked
	case proto.ByeHostClosed:
		return ReasonHostClosed
	case proto.ByeDenied:
		return ReasonDenied
	default:
		return ReasonLeft
	}
}

// lose ends the link but not the session: it connects again.
func (l *link) lose() {
	select {
	case l.ended <- endSignal{lost: true}:
	default:
	}
}

func (l *link) end(r Reason) {
	select {
	case l.ended <- endSignal{reason: r}:
	default:
	}
}

func (l *link) applyStatus(st byte) {
	s := l.s
	switch st {
	case proto.StatusWaiting:
		if s.State() != StateConnected {
			s.setState(StateWaiting, ReasonNone)
		}
	case proto.StatusAdmitted:
		l.admitted()
	case proto.StatusDenied:
		l.end(ReasonDenied)
	case proto.StatusFull:
		l.end(ReasonFull)
	case proto.StatusLocked:
		l.end(ReasonLocked)
	}
}

// admitted records that the forwarder admitted this link. The session is
// connected once it is also in the host's signed member list (see maybeConnected).
func (l *link) admitted() {
	s := l.s
	s.mu.Lock()
	s.fwdAdmitted = true
	s.mu.Unlock()
	if m := s.mp.Load(); m != nil && m.awayMember() {
		m.onAdmitted()
	}
	s.maybeConnected()
}

// maybeConnected moves the session to connected when the forwarder has admitted
// it and the host's signed member list holds this device.
func (s *Session) maybeConnected() {
	m := s.mp.Load()
	if m == nil {
		return
	}
	s.mu.Lock()
	ready := s.fwdAdmitted && m.inRoster.Load() && s.state != StateEnded
	// wasUp: already connected. Every roster the host sends lands here, so a
	// session that is up must not touch restartUntil: a roster that arrives
	// after HostRestarting would erase the announcement, and the guest would
	// give up on a host that is only updating.
	wasUp := s.state == StateConnected
	first := false
	if ready && !s.admittedOne {
		s.admittedOne, first = true, true
	}
	s.mu.Unlock()
	if !ready {
		return
	}
	if !wasUp {
		s.restartUntil.Store(0)
	}
	s.setState(StateConnected, ReasonNone)
	if first {
		s.saveRoom()
	}
}

// e2eChanged is called (without any lock held) when the member list or the keys
// changed.
func (s *Session) e2eChanged() {
	s.maybeConnected()
	s.notify()
}

// applyRoster stores a roster at least as new as the held revision. A Roster
// is only ever sent to admitted users, so it also proves admission.
func (s *Session) applyRoster(rev uint32, users []proto.RosterEntry) {
	s.mu.Lock()
	if s.haveRoster && int32(rev-s.rosterRev) < 0 {
		s.mu.Unlock()
		return
	}
	s.haveRoster, s.rosterRev = true, rev
	s.fwdRoster = append(s.fwdRoster[:0], users...)
	s.mu.Unlock()
	if m := s.mp.Load(); m != nil {
		uids := make([]uint8, len(users))
		for i, u := range users {
			uids[i] = u.ID
		}
		m.onForwarderRoster(uids)
	}
	if l := s.link.Load(); l != nil {
		l.admitted()
	}
	s.notify()
}

func (s *Session) saveRoom() {
	if s.cfg.Rooms == nil || !s.tgt.save {
		return
	}
	hostID, room := s.tgt.hostID, s.tgt.room
	if m := s.mp.Load(); m != nil {
		// A room saved by protocol v1 had no keys to pin: what the host told us
		// is saved now.
		if id, rid, ok := m.hostInfo(); ok {
			hostID, room = id, rid
		}
	}
	r := Room{HostKey: s.tgt.host, Label: s.cfg.Label, Candidates: s.tgt.cands, LastJoined: time.Now(), RoomID: room, Relay: s.tgt.relay}
	copy(r.HostSign[:], hostID.Ed25519)
	r.HostDevice = hostID.X25519
	if old, ok := s.cfg.Rooms.Get(s.tgt.host); ok {
		r.MoveVersion = old.MoveVersion
	}
	if s.tgt.relay {
		r.Registry, r.Rules = s.Docs()
		r.NameDoc, _ = s.roomName()
		if m := s.mp.Load(); m != nil {
			m.mu.Lock()
			r.Pass = bytes.Clone(m.rl.myPass)
			m.mu.Unlock()
		}
	}
	err := s.cfg.Rooms.Upsert(r)
	if err != nil {
		s.log.Warn("saving room failed", "err", err)
	}
}

// accept validates a Response. Response datagrams from candidate addresses
// are tried; only an authentic one (matching ephemeral prefix, valid Noise
// message 2) establishes the link.
func (l *link) accept(sk *sock, from netip.AddrPort, d []byte) {
	l.finMu.Lock()
	defer l.finMu.Unlock()
	if l.ps.Load() != nil {
		return
	}
	ps, uid, err := l.init.Finish(d)
	if err != nil {
		return
	}
	l.server.Store(&endpoint{addr: from, sock: sk})
	// Ask Windows to mark our voice as voice (Wi-Fi priority). qWave calls
	// can take milliseconds, so they run beside the read loop.
	l.wg.Add(1)
	go func() { defer l.wg.Done(); l.qosAdd(sk.conn, from) }()
	l.lastRecv.Store(time.Now().UnixNano())
	s := l.s
	s.mu.Lock()
	s.uid = uid
	s.mu.Unlock()
	l.ps.Store(ps)
	if m := s.mp.Load(); m != nil {
		m.onLinkUp(uid)
	}
	close(l.ready)
	go l.dropOthers(sk)
	s.notify()
}

func (l *link) sendPayload(pl []byte) error {
	ps := l.ps.Load()
	ep := l.server.Load()
	if ps == nil || ep == nil {
		return ErrNotConnected
	}
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	dg, err := ps.AppendData(l.dbuf[:0], pl)
	if err != nil {
		return err
	}
	_, err = ep.sock.conn.WriteToUDPAddrPort(dg, ep.addr)
	if err == nil {
		l.s.cfg.Meter.Sent(ep.addr.Addr(), len(dg))
	}
	return err
}

// sendVideo sends one video payload (a VideoC2S message).
func (l *link) sendVideo(pl []byte) error {
	ps := l.ps.Load()
	ep := l.server.Load()
	if ps == nil || ep == nil {
		return ErrNotConnected
	}
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	dg, err := ps.AppendData(l.dbuf[:0], pl)
	if err != nil {
		return err
	}
	_, err = ep.sock.conn.WriteToUDPAddrPort(dg, ep.addr)
	if err == nil {
		l.s.cfg.Meter.Sent(ep.addr.Addr(), len(dg))
		l.s.videoUp.Add(uint64(len(dg) + udpsock.Overhead(ep.addr.Addr())))
		l.s.cfg.Meter.VideoSent(ep.addr.Addr(), len(dg))
	}
	return err
}

func (l *link) sendVoice(v proto.Voice) error {
	ps := l.ps.Load()
	ep := l.server.Load()
	if ps == nil || ep == nil {
		return ErrNotConnected
	}
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	pl := proto.AppendVoiceC2S(l.pbuf[:0], v)
	dg, err := ps.AppendData(l.dbuf[:0], pl)
	if err != nil {
		return err
	}
	_, err = ep.sock.conn.WriteToUDPAddrPort(dg, ep.addr)
	if err == nil {
		l.s.cfg.Meter.Sent(ep.addr.Addr(), len(dg))
	}
	return err
}

func (l *link) sendPing() {
	s := l.s
	st := byte(0)
	if s.muted.Load() {
		st |= proto.PingMuted
	}
	if s.deaf.Load() {
		st |= proto.PingDeafened
	}
	if s.musicListen.Load() {
		st |= proto.PingMusic
	}
	// The loss byte is this client's own downlink loss, measured from the
	// packet counters; the server knows that by the PingLinkLoss bit. While
	// there is too little traffic to say, send it as "not reported" (v1.0.0
	// layout), which the server treats the same as no information.
	var loss uint8
	if pct, ok := s.DownLoss(); ok {
		st |= proto.PingLinkLoss
		loss = uint8(pct)
	}
	var buf [proto.PingLen]byte
	p := proto.Ping{
		TimestampMs: s.nowMs(), State: st,
		RTTMs:       uint16(min(s.rttMs.Load(), 65535)),
		LossPercent: loss,
	}
	binary.BigEndian.PutUint64(p.Echo[:], l.token.Load())
	pl := proto.AppendPing(buf[:0], p)
	_ = l.sendPayload(pl)
}

// sendPair sends one opaque pairwise message for user to.
func (l *link) sendPair(to uint8, opaque []byte) error {
	if len(opaque) == 0 || len(opaque) > proto.MaxPairOpaque {
		return ErrTooLarge
	}
	var b [2 + proto.MaxPairOpaque]byte
	return l.sendPayload(proto.AppendPairC2S(b[:0], to, opaque))
}

func (l *link) sendBye(reason byte) {
	if reason == noBye {
		return
	}
	var b [2]byte
	pl := proto.AppendBye(b[:0], reason)
	for i := 0; i < 3; i++ {
		_ = l.sendPayload(pl)
	}
}

type attemptResult int

const (
	resEnded attemptResult = iota
	resHandshakeTimeout
	resLost
	resCancelled
)

// run is the session's single control goroutine.
func (s *Session) run() {
	var failingSince time.Time
	backoff := time.Duration(0)
	everEstablished := false
	for {
		res, reason, established := s.attempt(&everEstablished)
		switch res {
		case resCancelled:
			s.finish(ReasonLeft)
			return
		case resEnded:
			s.finish(reason)
			return
		case resHandshakeTimeout:
			if !everEstablished {
				s.finish(ReasonUnreachable)
				return
			}
		}
		if established {
			failingSince, backoff = time.Time{}, 0
		}
		if failingSince.IsZero() {
			failingSince = time.Now()
		}
		if time.Since(failingSince) > s.cfg.Timings.ReconnectGiveUp && !s.hostRestarting() {
			s.finish(ReasonUnreachable)
			return
		}
		s.setState(StateReconnecting, ReasonNone)
		if backoff == 0 {
			backoff = s.cfg.Timings.BackoffStart
		} else {
			backoff = min(backoff*2, s.cfg.Timings.BackoffMax)
		}
		select {
		case <-s.ctx.Done():
			s.finish(ReasonLeft)
			return
		case <-time.After(backoff):
		}
	}
}

func (s *Session) finish(r Reason) {
	s.setState(StateEnded, r)
	if m := s.mp.Load(); m != nil {
		m.close() // no key outlives the session
	}
}

func (s *Session) nextTimestamp() uint64 {
	if st := s.cfg.Stamper; st != nil {
		return st.Next()
	}
	return proto.DefaultStamper.Next()
}

// attempt runs one connection: handshake on fresh sockets, then ping and
// watch until it fails or ends.
func (s *Session) attempt(everEstablished *bool) (res attemptResult, reason Reason, established bool) {
	tm := s.cfg.Timings
	s.mu.Lock()
	useInvite := s.tgt.secret != nil && !s.admittedOne
	s.mu.Unlock()
	var psk [32]byte
	p := proto.InitPayload{TimestampMs: s.nextTimestamp(), Mode: proto.ModeMember}
	if useInvite {
		psk = *s.tgt.secret
		p.Mode = proto.ModeInvite
		p.InviteID = invite.ID(psk)
	}
	init, err := proto.NewInitiator(s.cfg.Key, s.tgt.host, psk, p)
	if err != nil {
		return resEnded, ReasonInvalidInvite, false
	}
	l, err := s.newLink(s.tgt.cands, init)
	if err != nil {
		// Could not open a socket: treat as a failed attempt and retry later.
		select {
		case <-s.ctx.Done():
			return resCancelled, 0, false
		case <-time.After(tm.BackoffStart):
		}
		return resHandshakeTimeout, 0, false
	}
	s.link.Store(l)
	defer func() {
		s.link.Store(nil)
		s.connected.Store(false)
		if m := s.mp.Load(); m != nil {
			m.onLinkDown()
		}
		l.close()
	}()
	s.upLoss.Store(0)
	s.upJitter.Store(0)

	retrans := time.NewTicker(tm.HandshakeRetransmit)
	defer retrans.Stop()
	timeout := time.NewTimer(tm.HandshakeTimeout)
	defer timeout.Stop()
	l.sendInit()
wait:
	for {
		select {
		case <-l.ready:
			break wait
		case e := <-l.ended:
			if e.lost {
				return resLost, 0, false
			}
			return resEnded, e.reason, false // for instance: the host speaks another protocol version
		case <-retrans.C:
			l.sendInit()
		case <-timeout.C:
			return resHandshakeTimeout, 0, false
		case <-s.ctx.Done():
			return resCancelled, 0, false
		}
	}
	*everEstablished = true
	s.mu.Lock()
	s.haveRoster = false
	s.fwdAdmitted = false
	s.mu.Unlock()
	if s.State() == StateReconnecting {
		s.setState(StateConnecting, ReasonNone)
	}
	l.sendPing()

	ping := time.NewTicker(tm.PingInterval)
	defer ping.Stop()
	lastTick, skipped := time.Now(), false
	for {
		select {
		case e := <-l.ended:
			if e.lost {
				return resLost, 0, true
			}
			return resEnded, e.reason, true
		case <-ping.C:
			now := time.Now()
			lost, stalled := silent(now, lastTick, l.lastRecv.Load(), tm, skipped)
			if lost {
				return resLost, 0, true
			}
			lastTick, skipped = now, stalled
			l.sendPing()
		case <-s.pingNow:
			l.sendPing()
		case <-s.ctx.Done():
			if r := byte(s.leaveReason.Load()); r != noBye && r != proto.ByeRestart {
				if m := s.mp.Load(); m != nil {
					m.sendPassEnd() // a guest that leaves says so, so the members end its pass
				}
			}
			l.sendBye(byte(s.leaveReason.Load()))
			return resCancelled, 0, true
		}
	}
}

// sendMusic sends one music payload (audio, track data or a NACK), counted as
// music traffic like sendVideo counts video.
func (l *link) sendMusic(pl []byte) error {
	ps := l.ps.Load()
	ep := l.server.Load()
	if ps == nil || ep == nil {
		return ErrNotConnected
	}
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	dg, err := ps.AppendData(l.dbuf[:0], pl)
	if err != nil {
		return err
	}
	_, err = ep.sock.conn.WriteToUDPAddrPort(dg, ep.addr)
	if err == nil {
		l.s.cfg.Meter.Sent(ep.addr.Addr(), len(dg))
		l.s.musicUp.Add(uint64(len(dg) + udpsock.Overhead(ep.addr.Addr())))
		l.s.cfg.Meter.MusicSent(ep.addr.Addr(), len(dg))
	}
	return err
}

// silent reports whether the link has heard nothing for the silence timeout.
// A tick that comes much later than the ping interval means this process did
// not run (a game or the system held every core): the answers to its pings may
// be waiting in the socket, unread, so that round does not count (stalled) and
// the next one, an interval later, decides. Never two rounds in a row
// (skipped), so a process that is always late still notices a dead link.
// Without this a stall of a few seconds drops a link that is fine.
func silent(now, lastTick time.Time, lastRecv int64, tm Timings, skipped bool) (lost, stalled bool) {
	if !skipped && now.Sub(lastTick) > 3*tm.PingInterval {
		return false, true
	}
	return now.UnixNano()-lastRecv > int64(tm.SilenceTimeout), false
}

// qosAdd marks the voice sent on c to dest, when c is a real socket.
func (l *link) qosAdd(c udpsock.PacketConn, dest netip.AddrPort) {
	if sk, ok := udpsock.Socket(c); ok {
		_, _ = l.qos.Add(sk, dest)
	}
}
