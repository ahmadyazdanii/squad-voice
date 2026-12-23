package server

import "squadvoice/internal/proto"

// Pairwise messages between members (protocol v2). Members open Noise channels
// to each other (docs/11, section 11.5) and the forwarder carries them as
// opaque datagrams: it checks who may talk to whom and the size and rate, and
// adds the sender's user ID, which it takes from the session. It never parses
// the opaque part and holds no key for it.
const (
	// maxWaitingPair and maxWaitingPairBytes bound the pairwise datagrams one
	// waiting person may send through a relay before it is admitted.
	maxWaitingPair      = 256
	maxWaitingPairBytes = 128 << 10

	// pairRate and pairBurst limit the pairwise messages of one session per
	// second. A signed member list takes up to 4 datagrams and a join sends a
	// handful of handshakes and keys to every member, so this is generous, and
	// still bounds what one authenticated session costs the room.
	pairRate  = 100.0
	pairBurst = 100.0
)

// pair relays one pairwise message. Rules:
//   - an admitted user may send to any other admitted user;
//   - the host (its member client) may also send to a waiting user, to answer
//     the user's handshake;
//   - a waiting user may send to the host only, which is how it asks to join;
//     on a relay whose owner is not in the room, the manage session of the room
//     stands in for the host (relay_approve.go). A member cannot reach it.
//
// Everything else is dropped silently.
func (r *reader) pair(sc *sess, pl []byte, now int64) {
	to, opaque, err := proto.ParsePairC2S(pl)
	if err != nil || !sc.pairl.allowAt(now, pairRate, pairBurst) {
		return
	}
	s := r.s
	st := sc.state.Load()
	if st != stAdmitted && st != stWaiting {
		return
	}
	if to == sc.uid {
		return
	}
	fromHost := s.isHostKey(sc.key)
	var dst *sess
	s.mu.RLock()
	for _, rc := range *s.room.Load() {
		if rc.uid == to {
			dst = rc
			break
		}
	}
	if dst == nil && fromHost {
		for _, pe := range s.pending {
			if pe.sess.uid == to && pe.sess.state.Load() == stWaiting {
				dst = pe.sess
				break
			}
		}
	}
	toHost := dst != nil && s.isHostKey(dst.key)
	if dst == nil && st == stWaiting {
		if m := s.managePairTargetLocked(to); m != nil {
			dst, toHost = m, true
		}
	}
	s.mu.RUnlock()
	if dst == nil || (st == stWaiting && !toHost) {
		return
	}
	if st == stWaiting && s.rel != nil {
		// A relay bounds what a person who is not admitted yet can make it carry
		// (to the owner only): a few handshakes and a join request need far less.
		if sc.waitPair.Add(1) > maxWaitingPair || sc.waitPairBytes.Add(uint32(len(opaque))) > maxWaitingPairBytes {
			return
		}
	}
	var buf [2 + proto.MaxPairOpaque]byte
	s.sendPayload(dst, proto.AppendPairS2C(buf[:0], sc.uid, opaque))
}
