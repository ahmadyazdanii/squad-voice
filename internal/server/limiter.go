package server

import (
	"net/netip"
	"sync"
	"time"
)

// handshakeLimiter limits Inits by what the sender proved.
//
// An Init whose mac1 is valid but that carries no valid mac2 has proved only
// that it knows the host's key. Those share ONE global bucket (unproven) and no
// per-source table, so no source address (spoofed or not) has a bucket to
// fill. When it is empty the Init gets a cookie reply and costs no curve work.
// An Init with a valid mac2 comes from an address that can receive: it is
// charged to its source (5/s, burst 10, a whole /64 for IPv6) and to a larger
// global bucket (proven). Cookie replies themselves have a total rate cap.
type handshakeLimiter struct {
	mu       sync.Mutex
	ips      map[netip.Addr]*bucket
	global   bucket // proven Inits
	unproven bucket // Inits with a valid mac1 and no valid mac2
	replies  bucket // cookie replies and update-required answers sent
}

type bucket struct {
	tokens float64
	last   time.Time
}

const (
	perIPRate   = 5.0
	perIPBurst  = 10.0
	globalRate  = 500.0
	globalBurst = 500.0
	// Inits that have not proven their address (no valid mac2), all sources together.
	unprovenRate  = 20.0
	unprovenBurst = 50.0
	// Cookie replies, all sources together.
	replyRate   = 1000.0
	replyBurst  = 1000.0
	maxLimitIPs = 4096
)

func newLimiter() *handshakeLimiter {
	return &handshakeLimiter{ips: map[netip.Addr]*bucket{}, global: bucket{tokens: globalBurst},
		unproven: bucket{tokens: unprovenBurst}, replies: bucket{tokens: replyBurst}}
}

func (b *bucket) take(now time.Time, rate, burst float64) bool {
	if !b.last.IsZero() {
		b.tokens += now.Sub(b.last).Seconds() * rate
		if b.tokens > burst {
			b.tokens = burst
		}
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// unprovenAllow charges an Init that has no valid mac2 to the shared bucket.
func (l *handshakeLimiter) unprovenAllow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unproven.take(now, unprovenRate, unprovenBurst)
}

// replyAllow charges one answer (cookie reply, update required) to the cap on
// what the host sends to strangers.
func (l *handshakeLimiter) replyAllow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.replies.take(now, replyRate, replyBurst)
}

// allow charges an Init with a valid mac2 to its source and to the global
// bucket of proven Inits.
func (l *handshakeLimiter) allow(ip netip.Addr, now time.Time) bool {
	if ip.Is6() {
		ip = netip.PrefixFrom(ip, 64).Masked().Addr() // one host owns a whole /64
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.ips[ip]
	if b == nil {
		if len(l.ips) >= maxLimitIPs {
			l.pruneLocked(now)
			if len(l.ips) >= maxLimitIPs {
				l.evictOldestLocked() // a full table gives way to the newest source, it does not refuse it
			}
		}
		b = &bucket{tokens: perIPBurst}
		l.ips[ip] = b
	}
	if !b.take(now, perIPRate, perIPBurst) {
		return false
	}
	return l.global.take(now, globalRate, globalBurst)
}

func (l *handshakeLimiter) evictOldestLocked() {
	var oldest netip.Addr
	var at time.Time
	first := true
	for ip, b := range l.ips {
		if first || b.last.Before(at) {
			oldest, at, first = ip, b.last, false
		}
	}
	if !first {
		delete(l.ips, oldest)
	}
}

func (l *handshakeLimiter) pruneLocked(now time.Time) {
	for ip, b := range l.ips {
		if now.Sub(b.last) > 3*time.Second {
			delete(l.ips, ip)
		}
	}
}

func (l *handshakeLimiter) prune(now time.Time) {
	l.mu.Lock()
	l.pruneLocked(now)
	l.mu.Unlock()
}

// Bounds on the handshake work of all rooms of a relay together. Each room has
// the buckets above; these are twice what one room's buckets let through, so that
// a flood on one room leaves at least as much for the others. A room's reserve is
// spent first and belongs to it alone, so no flood elsewhere keeps people out.
const (
	relayProvenRate    = 2 * globalRate
	relayProvenBurst   = 2 * globalBurst
	relayUnprovenRate  = 2 * unprovenRate
	relayUnprovenBurst = 2 * unprovenBurst

	reserveProvenRate    = 20.0
	reserveProvenBurst   = 20.0
	reserveUnprovenRate  = 2.0
	reserveUnprovenBurst = 5.0
)

// WorkBound bounds the handshake work of the rooms of one relay: at most the
// shared rates plus one reserve per room.
type WorkBound struct {
	mu               sync.Mutex
	proven, unproven bucket
}

// NewWorkBound returns a bound with full buckets.
func NewWorkBound() *WorkBound {
	return &WorkBound{proven: bucket{tokens: relayProvenBurst}, unproven: bucket{tokens: relayUnprovenBurst}}
}

// Room returns the RelayConfig.Work of one room.
func (w *WorkBound) Room() func(proven bool, now time.Time) bool {
	ownProven, ownUnproven := bucket{tokens: reserveProvenBurst}, bucket{tokens: reserveUnprovenBurst}
	return func(proven bool, now time.Time) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		if proven {
			return ownProven.take(now, reserveProvenRate, reserveProvenBurst) ||
				w.proven.take(now, relayProvenRate, relayProvenBurst)
		}
		return ownUnproven.take(now, reserveUnprovenRate, reserveUnprovenBurst) ||
			w.unproven.take(now, relayUnprovenRate, relayUnprovenBurst)
	}
}

// voiceLimiter is a per-session token bucket for voice packets.
type voiceLimiter struct {
	mu     sync.Mutex
	tokens float64
	last   int64 // unix nanos
}

func (v *voiceLimiter) allow(nowNs int64) bool {
	return v.allowAt(nowNs, MaxVoicePerSecond, voiceBurst)
}

func (v *voiceLimiter) allowAt(nowNs int64, rate, burst float64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.last == 0 {
		v.tokens = burst
	} else {
		v.tokens += float64(nowNs-v.last) / 1e9 * rate
		if v.tokens > burst {
			v.tokens = burst
		}
	}
	v.last = nowNs
	if v.tokens < 1 {
		return false
	}
	v.tokens--
	return true
}
