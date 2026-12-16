// Package relaywire holds what the owner of a private relay and the relay
// agree on: the SQR1 relay address, the claim code, and the owner control
// messages (docs/12-relay.md and docs/02-protocol.md). Every parser treats its
// input as hostile: exact lengths, bounds before allocation, no trailing bytes.
package relaywire

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/netip"
	"strings"
	"unicode"

	"squadvoice/internal/proto"
)

// AddressPrefix starts every relay address.
const AddressPrefix = "SQR1-"

// Address limits.
const (
	// MaxCandidates is the most public addresses a relay address holds.
	MaxCandidates = 8
	addressFormat = 1
	maxAddressLen = 1024
	// MaxRawAddress bounds the binary form (it must fit a signed RelayMove).
	MaxRawAddress = 1 + 32 + 1 + MaxCandidates*19
)

// ErrAddress is returned for any malformed relay address. It does not say
// which part was wrong.
var ErrAddress = errors.New("relaywire: invalid relay address")

// Address is a decoded SQR1 relay address: the relay's X25519 public key (its
// Noise static key and the key every Init's mac1 is made with) and the public
// addresses it listens on.
type Address struct {
	Key        [32]byte
	Candidates []netip.AddrPort
}

func validCandidate(a netip.Addr, port uint16) bool {
	return port != 0 && a.IsValid() && !a.IsUnspecified() && !a.IsMulticast() && !a.Is4In6() && a.Zone() == ""
}

func checksum(body []byte) [2]byte {
	h := sha256.New()
	h.Write([]byte("squadvoice sqr1 checksum"))
	h.Write(body)
	var s [32]byte
	h.Sum(s[:0])
	return [2]byte{s[0], s[1]}
}

// Marshal returns the binary form without checksum:
//
//	format(1)=1 | relay X25519(32) | count(1) | count x { kind(1)=4|6 | address(4|16) | port(2 BE) }
func (a *Address) Marshal() ([]byte, error) {
	if a.Key == ([32]byte{}) || len(a.Candidates) == 0 || len(a.Candidates) > MaxCandidates {
		return nil, ErrAddress
	}
	b := make([]byte, 0, MaxRawAddress)
	b = append(b, addressFormat)
	b = append(b, a.Key[:]...)
	b = append(b, byte(len(a.Candidates)))
	for _, c := range a.Candidates {
		ip := c.Addr().Unmap()
		if !validCandidate(ip, c.Port()) {
			return nil, ErrAddress
		}
		if ip.Is4() {
			v := ip.As4()
			b = append(b, 4)
			b = append(b, v[:]...)
		} else {
			v := ip.As16()
			b = append(b, 6)
			b = append(b, v[:]...)
		}
		b = append(b, byte(c.Port()>>8), byte(c.Port()))
	}
	return b, nil
}

// Encode renders the address as SQR1-<Crockford base32 of Marshal() and a
// 2 byte checksum>.
func (a *Address) Encode() (string, error) {
	b, err := a.Marshal()
	if err != nil {
		return "", err
	}
	sum := checksum(b)
	return AddressPrefix + proto.EncodeBase32(append(b, sum[:]...)), nil
}

// Unmarshal parses the binary form strictly (no checksum).
func Unmarshal(b []byte) (*Address, error) {
	if len(b) < 1+32+1+7 || len(b) > MaxRawAddress || b[0] != addressFormat {
		return nil, ErrAddress
	}
	a := &Address{}
	copy(a.Key[:], b[1:33])
	if a.Key == ([32]byte{}) {
		return nil, ErrAddress
	}
	n := int(b[33])
	if n < 1 || n > MaxCandidates {
		return nil, ErrAddress
	}
	rest := b[34:]
	for i := 0; i < n; i++ {
		if len(rest) < 1 {
			return nil, ErrAddress
		}
		var ip netip.Addr
		switch rest[0] {
		case 4:
			if len(rest) < 7 {
				return nil, ErrAddress
			}
			ip = netip.AddrFrom4([4]byte(rest[1:5]))
			rest = rest[5:]
		case 6:
			if len(rest) < 19 {
				return nil, ErrAddress
			}
			ip = netip.AddrFrom16([16]byte(rest[1:17]))
			rest = rest[17:]
		default:
			return nil, ErrAddress
		}
		port := uint16(rest[0])<<8 | uint16(rest[1])
		rest = rest[2:]
		if !validCandidate(ip, port) {
			return nil, ErrAddress
		}
		a.Candidates = append(a.Candidates, netip.AddrPortFrom(ip, port))
	}
	if len(rest) != 0 {
		return nil, ErrAddress
	}
	return a, nil
}

// DecodeAddress parses an SQR1 address: prefix, base32, checksum and bounds.
// Case, spaces and dashes after the prefix are ignored.
func DecodeAddress(s string) (*Address, error) {
	if len(s) > maxAddressLen {
		return nil, ErrAddress
	}
	s = strings.TrimSpace(s)
	if len(s) < len(AddressPrefix) || !strings.EqualFold(s[:len(AddressPrefix)], AddressPrefix) {
		return nil, ErrAddress
	}
	var sb strings.Builder
	for _, r := range s[len(AddressPrefix):] {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		if r > unicode.MaxASCII {
			return nil, ErrAddress
		}
		sb.WriteRune(r)
	}
	raw, err := proto.DecodeBase32(sb.String())
	if err != nil || len(raw) < 3 {
		return nil, ErrAddress
	}
	body, sum := raw[:len(raw)-2], raw[len(raw)-2:]
	want := checksum(body)
	if subtle.ConstantTimeCompare(want[:], sum) != 1 {
		return nil, ErrAddress
	}
	return Unmarshal(body)
}
