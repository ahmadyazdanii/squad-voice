package proto

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/crypto/blake2s"
)

// The cookie mechanism, as in WireGuard: a host that is busy with Inits from
// strangers (whose mac1 is valid, so they know the host's key) does not do
// public-key work for them. It answers a CookieReply, a cookie that is a MAC of
// the sender's own address and port, and the sender repeats its Init with the
// cookie in mac2. Only a sender that can receive at the address it claims can do
// that, so a flood from addresses an attacker does not own (a spoofed address
// of a real member included) cannot lock the real member out.

// CookieLife is how often the host's cookie secret is replaced. The previous
// secret stays valid, so a cookie is valid for at least this long.
const CookieLife = 2 * time.Minute

// CookieSecrets is the host's secret behind its cookies. The zero value is
// ready to use. It keeps no state per source.
type CookieSecrets struct {
	mu        sync.Mutex
	cur, prev [32]byte
	at        time.Time // when cur was made
}

func (c *CookieSecrets) rotateLocked(now time.Time) {
	switch {
	case c.at.IsZero() || now.Sub(c.at) >= 2*CookieLife || now.Before(c.at.Add(-time.Minute)):
		// first use, a long idle time, or the clock jumped back: nothing old stays
		rand.Read(c.cur[:])
		rand.Read(c.prev[:])
		c.at = now
	case now.Sub(c.at) >= CookieLife:
		c.prev = c.cur
		rand.Read(c.cur[:])
		c.at = now
	}
}

func cookieOf(secret *[32]byte, from netip.AddrPort) [CookieLen]byte {
	h, _ := blake2s.New256(secret[:])
	a := from.Addr().Unmap().As16()
	h.Write(a[:])
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], from.Port())
	h.Write(p[:])
	var sum [32]byte
	h.Sum(sum[:0])
	var out [CookieLen]byte
	copy(out[:], sum[:CookieLen])
	return out
}

// Cookie returns the cookie for a sender at from.
func (c *CookieSecrets) Cookie(from netip.AddrPort, now time.Time) [CookieLen]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rotateLocked(now)
	return cookieOf(&c.cur, from)
}

func mac2Of(cookie *[CookieLen]byte, body []byte) [CookieLen]byte {
	h, _ := blake2s.New256(cookie[:])
	h.Write(body)
	var sum [32]byte
	h.Sum(sum[:0])
	var out [CookieLen]byte
	copy(out[:], sum[:CookieLen])
	return out
}

// CheckInitMAC2 reports whether d (which has passed CheckInitMAC1) carries a
// valid mac2 for a sender at from: made with the cookie the host would give that
// address now or before its last secret change. A zero mac2 (no cookie) is not
// valid. The comparison takes the same time whatever matches.
func (c *CookieSecrets) CheckInitMAC2(from netip.AddrPort, d []byte, now time.Time) bool {
	if len(d) != InitLen {
		return false
	}
	got := d[InitBodyLen:]
	var zero [CookieLen]byte
	if hmac.Equal(got, zero[:]) {
		return false
	}
	c.mu.Lock()
	c.rotateLocked(now)
	cur, prev := cookieOf(&c.cur, from), cookieOf(&c.prev, from)
	c.mu.Unlock()
	w1, w2 := mac2Of(&cur, d[:InitBodyLen]), mac2Of(&prev, d[:InitBodyLen])
	ok1, ok2 := hmac.Equal(got, w1[:]), hmac.Equal(got, w2[:])
	return ok1 || ok2
}

// InitMAC1 returns the mac1 of an Init datagram (the caller checked its length).
func InitMAC1(d []byte) (m [CookieLen]byte) {
	copy(m[:], d[InitNoiseEnd:InitBodyLen])
	return m
}

// AppendCookieReply appends the answer to the Init whose mac1 is mac1.
func AppendCookieReply(dst []byte, mac1, cookie [CookieLen]byte) []byte {
	dst = append(dst, TypeCookieReply, Version)
	dst = append(dst, mac1[:]...)
	return append(dst, cookie[:]...)
}

// ParseCookieReply parses a cookie reply (exact length and version).
func ParseCookieReply(d []byte) (mac1, cookie [CookieLen]byte, err error) {
	if len(d) != CookieReplyLen || d[0] != TypeCookieReply || d[1] != Version {
		return mac1, cookie, ErrMalformed
	}
	copy(mac1[:], d[2:2+CookieLen])
	copy(cookie[:], d[2+CookieLen:])
	return mac1, cookie, nil
}

// MAC1 is the mac1 of this Initiator's Init, which a cookie reply to it echoes.
func (in *Initiator) MAC1() [CookieLen]byte { return in.mac1 }

// DatagramWithCookie returns the same Init with mac2 made from cookie. It is a
// new slice; Datagram is unchanged. The cookie belongs to the one address it
// came from and is valid only for the socket (address and port) it was asked
// with.
func (in *Initiator) DatagramWithCookie(cookie [CookieLen]byte) []byte {
	d := append([]byte(nil), in.datagram...)
	m := mac2Of(&cookie, d[:InitBodyLen])
	copy(d[InitBodyLen:], m[:])
	return d
}

// AcceptCookieReply returns the cookie in d if d is a cookie reply to this
// Initiator's Init: it must echo this Init's mac1. The caller must also check
// that it came from the address the Init was sent to.
func (in *Initiator) AcceptCookieReply(d []byte) (cookie [CookieLen]byte, ok bool) {
	mac1, cookie, err := ParseCookieReply(d)
	if err != nil || !hmac.Equal(mac1[:], in.mac1[:]) {
		return cookie, false
	}
	return cookie, true
}

type jarKey struct {
	remote netip.AddrPort
	local  uint16
}

type jarEntry struct {
	cookie [CookieLen]byte
	until  time.Time
}

// maxJar bounds a CookieJar: a client talks to a handful of hosts.
const maxJar = 32

// CookieJar is what a client keeps of the cookies hosts gave it: per host
// address and per local port (a cookie is made for the sender's address and
// port, so it is of no use from another socket). The zero value is ready to use
// and it is safe for concurrent use.
type CookieJar struct {
	mu sync.Mutex
	m  map[jarKey]jarEntry
}

// Get returns the cookie for Inits sent from local port to remote, if one is
// still valid.
func (j *CookieJar) Get(remote netip.AddrPort, local uint16, now time.Time) (c [CookieLen]byte, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.m[jarKey{remote, local}]
	if !ok || !now.Before(e.until) {
		return c, false
	}
	return e.cookie, true
}

// Put remembers a cookie for CookieLife and reports whether it is new: not the
// cookie already held (and still valid) for that host and port. A client
// repeats its Init at once only for a cookie that is new, so a host that keeps
// sending the same cookie reply can never make it loop.
func (j *CookieJar) Put(remote netip.AddrPort, local uint16, c [CookieLen]byte, now time.Time) (isNew bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	k := jarKey{remote, local}
	if e, ok := j.m[k]; ok && now.Before(e.until) && hmac.Equal(e.cookie[:], c[:]) {
		return false
	}
	if j.m == nil {
		j.m = map[jarKey]jarEntry{}
	}
	if len(j.m) >= maxJar {
		for kk, e := range j.m {
			if !now.Before(e.until) {
				delete(j.m, kk)
			}
		}
		for kk := range j.m { // still full: make room
			if len(j.m) < maxJar {
				break
			}
			delete(j.m, kk)
		}
	}
	j.m[k] = jarEntry{cookie: c, until: now.Add(CookieLife)}
	return true
}
