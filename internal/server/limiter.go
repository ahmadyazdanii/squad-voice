package server

import (
	"net/netip"
	"sync"
	"time"
)

// handshakeLimiter enforces 5/s (burst 10) per source IP and 50/s globally.
type handshakeLimiter struct {
	mu     sync.Mutex
	ips    map[netip.Addr]*bucket
	global bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

const (
	perIPRate   = 5.0
	perIPBurst  = 10.0
	globalRate  = 50.0
	globalBurst = 50.0
	maxLimitIPs = 4096
)

func newLimiter() *handshakeLimiter {
	return &handshakeLimiter{ips: map[netip.Addr]*bucket{}, global: bucket{tokens: globalBurst}}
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
				return false // fail closed rather than grow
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
