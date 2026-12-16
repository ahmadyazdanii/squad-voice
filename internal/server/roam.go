package server

import (
	"crypto/rand"
	"crypto/subtle"
	"net/netip"

	"squadvoice/internal/proto"
)

// Roaming. A session moves to the address of the newest authenticated packet it
// receives (docs/02 2.9.1). Whoever holds a session's keys can therefore make the
// forwarder send what the session is entitled to receive to ANY address, by
// sending a valid packet that claims it as its source. Voice and control traffic
// are small, but a screen share, its sound and the music are not: sent to the
// address of someone who never asked, they would be an attack on that person.
//
// So a session has a roaming token. Every Pong carries it; a Ping echoes the
// newest it received. A new address gets a new token, and until a Ping from that
// address has echoed it (which only someone who receives there can do: the Pong
// is sealed for the session), the forwarder sends the session no video, share
// sound or music (bulkType). The address a session was confirmed on counts as
// proven.
//
// The state is guarded by sess.rm; proven is read without it on the send path.

// roamed moves the session to ep and takes a new token: the new address has not
// proven anything yet.
func (sc *sess) roamed(ep *endpoint) {
	sc.rm.Lock()
	sc.loc.Store(ep)
	sc.tok = newToken()
	sc.proven.Store(false)
	sc.rm.Unlock()
}

// token is the token a Pong carries now.
func (sc *sess) token() [proto.TokenLen]byte {
	sc.rm.Lock()
	defer sc.rm.Unlock()
	return sc.tok
}

// echoed records a Ping from from that carries echo: if from is the session's
// current address and echo is the current token, the address is proven.
func (sc *sess) echoed(from netip.AddrPort, echo [proto.TokenLen]byte) {
	sc.rm.Lock()
	defer sc.rm.Unlock()
	if ep := sc.loc.Load(); ep != nil && ep.addr == from && subtle.ConstantTimeCompare(echo[:], sc.tok[:]) == 1 {
		sc.proven.Store(true)
	}
}

// confirmedAt marks the address the session was confirmed on as proven.
func (sc *sess) confirmedAt(from netip.AddrPort) {
	sc.rm.Lock()
	defer sc.rm.Unlock()
	if ep := sc.loc.Load(); ep != nil && ep.addr == from {
		sc.proven.Store(true)
	}
}

func newToken() (t [proto.TokenLen]byte) {
	for t == ([proto.TokenLen]byte{}) { // zero means "none yet" in a Ping
		rand.Read(t[:])
	}
	return t
}

// bulkType reports whether a payload is the kind that must not go to an address
// that has not proven itself: relayed screen share video (its repairs too), share
// sound, and the music player's audio and track data (and the repairs of both).
// Voice, control traffic, feedback and the small music state are not.
func bulkType(t byte) bool {
	switch t {
	case proto.MsgVideoS2C, proto.MsgShareAudioS2C, proto.MsgMusicAudioS2C, proto.MsgMusicMetaS2C:
		return true
	}
	return false
}

// roamNoticeRate bounds the notices one session can cause (per second): each is
// an answer to a packet from a new address, which a member with a valid key can
// make from as many addresses as it likes.
const roamNoticeRate = 5

// roamNotice tells the new address its token at once, with a Pong that echoes no
// Ping (timestamp zero): the client answers a new token with a Ping, so a real
// change of address is proven after about one round trip and not at the next
// ping.
func (r *reader) roamNotice(sc *sess, now int64) {
	if !sc.rml.allowAt(now, roamNoticeRate, roamNoticeRate) {
		return
	}
	r.out = proto.AppendPong(r.out[:0], 0, sc.token())
	ep := sc.loc.Load()
	if dg, err := sc.ps.AppendData(r.dg[:0], r.out); err == nil {
		if _, err := ep.conn.WriteToUDPAddrPort(dg, ep.addr); err == nil {
			r.s.meter.Sent(ep.addr.Addr(), len(dg))
		}
	}
}
