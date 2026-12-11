// Package nat discovers how the host can be reached: STUN, UPnP, and local
// interface addresses.
package nat

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync"
	"time"
)

const (
	stunMagic       = 0x2112A442
	stunBindingReq  = 0x0001
	stunBindingResp = 0x0101
	attrMapped      = 0x0001
	attrXorMapped   = 0x0020
	stunHeaderLen   = 20
)

// STUN performs binding requests over a socket the caller owns (the server's
// own UDP socket, so the mapped port is the one peers must use). The caller's
// read loop must pass every datagram that might be a STUN response to Handle.
type STUN struct {
	send func(to netip.AddrPort, b []byte) error

	mu      sync.Mutex
	pending map[[12]byte]*stunReq
}

type stunReq struct {
	server netip.AddrPort
	result chan netip.AddrPort
}

// maxPending bounds concurrent queries.
const maxPending = 8

// NewSTUN creates a client. send must transmit b from the shared socket.
func NewSTUN(send func(to netip.AddrPort, b []byte) error) *STUN {
	return &STUN{send: send, pending: map[[12]byte]*stunReq{}}
}

// ErrSTUNTimeout is returned when no valid response arrives in time.
var ErrSTUNTimeout = errors.New("nat: stun timeout")

// Query asks server for our public address. It retransmits every 400 ms until
// ctx ends.
func (s *STUN) Query(ctx context.Context, server netip.AddrPort) (netip.AddrPort, error) {
	server = netip.AddrPortFrom(server.Addr().Unmap(), server.Port())
	var tx [12]byte
	if _, err := rand.Read(tx[:]); err != nil {
		return netip.AddrPort{}, err
	}
	req := &stunReq{server: server, result: make(chan netip.AddrPort, 1)}
	s.mu.Lock()
	if len(s.pending) >= maxPending {
		s.mu.Unlock()
		return netip.AddrPort{}, errors.New("nat: too many stun queries")
	}
	s.pending[tx] = req
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, tx)
		s.mu.Unlock()
	}()

	var pkt [stunHeaderLen]byte
	binary.BigEndian.PutUint16(pkt[0:], stunBindingReq)
	binary.BigEndian.PutUint32(pkt[4:], stunMagic)
	copy(pkt[8:], tx[:])

	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	for {
		if err := s.send(server, pkt[:]); err != nil {
			return netip.AddrPort{}, err
		}
		select {
		case a := <-req.result:
			return a, nil
		case <-t.C:
		case <-ctx.Done():
			return netip.AddrPort{}, ErrSTUNTimeout
		}
	}
}

// Handle consumes b if it is a response to a pending query from the queried
// address. It reports whether the datagram was consumed. It never allocates
// for non-STUN input.
func (s *STUN) Handle(from netip.AddrPort, b []byte) bool {
	if len(b) < stunHeaderLen || binary.BigEndian.Uint32(b[4:]) != stunMagic {
		return false
	}
	var tx [12]byte
	copy(tx[:], b[8:20])
	s.mu.Lock()
	req, ok := s.pending[tx]
	s.mu.Unlock()
	if !ok {
		return false
	}
	from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	if from != req.server {
		return false
	}
	if binary.BigEndian.Uint16(b) != stunBindingResp {
		return true // an error response from the right server: consume, ignore
	}
	addr, ok := parseMapped(b)
	if !ok {
		return true
	}
	select {
	case req.result <- addr:
	default:
	}
	return true
}

func parseMapped(b []byte) (netip.AddrPort, bool) {
	n := int(binary.BigEndian.Uint16(b[2:]))
	if n > len(b)-stunHeaderLen {
		return netip.AddrPort{}, false
	}
	attrs := b[stunHeaderLen : stunHeaderLen+n]
	var plain netip.AddrPort
	var havePlain bool
	for len(attrs) >= 4 {
		typ := binary.BigEndian.Uint16(attrs)
		l := int(binary.BigEndian.Uint16(attrs[2:]))
		if 4+l > len(attrs) {
			return netip.AddrPort{}, false
		}
		val := attrs[4 : 4+l]
		switch typ {
		case attrXorMapped:
			if a, ok := decodeAddr(val, b[4:20], true); ok {
				return a, true
			}
		case attrMapped:
			if a, ok := decodeAddr(val, b[4:20], false); ok {
				plain, havePlain = a, true
			}
		}
		adv := 4 + (l+3)&^3
		if adv > len(attrs) {
			break
		}
		attrs = attrs[adv:]
	}
	return plain, havePlain
}

// decodeAddr parses a (XOR-)MAPPED-ADDRESS value. magicTx is the 16 bytes of
// magic cookie plus transaction ID used for XOR.
func decodeAddr(v, magicTx []byte, xor bool) (netip.AddrPort, bool) {
	if len(v) < 4 {
		return netip.AddrPort{}, false
	}
	port := binary.BigEndian.Uint16(v[2:])
	if xor {
		port ^= uint16(stunMagic >> 16)
	}
	var a netip.Addr
	switch v[1] {
	case 1:
		if len(v) != 8 {
			return netip.AddrPort{}, false
		}
		var ip [4]byte
		copy(ip[:], v[4:8])
		if xor {
			for i := range ip {
				ip[i] ^= magicTx[i]
			}
		}
		a = netip.AddrFrom4(ip)
	case 2:
		if len(v) != 20 {
			return netip.AddrPort{}, false
		}
		var ip [16]byte
		copy(ip[:], v[4:20])
		if xor {
			for i := range ip {
				ip[i] ^= magicTx[i]
			}
		}
		a = netip.AddrFrom16(ip).Unmap()
	default:
		return netip.AddrPort{}, false
	}
	if port == 0 || a.IsUnspecified() {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a, port), true
}

// ResolveSTUN resolves host:port to an IPv4 address for a STUN server.
func ResolveSTUN(ctx context.Context, hostport string) (netip.AddrPort, error) {
	if ap, err := netip.ParseAddrPort(hostport); err == nil {
		return ap, nil
	}
	host, port, err := splitHostPort(hostport)
	if err != nil {
		return netip.AddrPort{}, err
	}
	addrs, err := lookupIPv4(ctx, host)
	if err != nil || len(addrs) == 0 {
		return netip.AddrPort{}, errors.New("nat: cannot resolve stun server")
	}
	return netip.AddrPortFrom(addrs[0], port), nil
}
