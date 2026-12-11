// Package invite encodes invite codes and manages invite lifecycle.
package invite

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/netip"
	"strings"
	"unicode"

	"squadvoice/internal/proto"
)

// Prefix starts every invite code.
const Prefix = "SQ1-"

// MaxCandidates is the largest number of candidate addresses in an invite.
const MaxCandidates = 8

// maxCodeLen bounds what Decode will look at (67 + 8*19 raw bytes in base32,
// plus separators the user may have pasted).
const maxCodeLen = 1024

// ErrInvalid is returned for any malformed invite code. It deliberately does
// not say which part was wrong.
var ErrInvalid = errors.New("invite: invalid code")

// Invite is the decoded content of an invite code.
type Invite struct {
	HostKey    [32]byte
	Secret     [32]byte
	Candidates []netip.AddrPort
}

// ID is the invite ID sent in the Init payload: the first 8 bytes of
// SHA-256("squadvoice invite id" || secret).
func ID(secret [32]byte) [8]byte {
	h := sha256.New()
	h.Write([]byte("squadvoice invite id"))
	h.Write(secret[:])
	var id [8]byte
	copy(id[:], h.Sum(nil))
	return id
}

// ID returns the invite's ID.
func (i *Invite) ID() [8]byte { return ID(i.Secret) }

func checksum(b []byte) [2]byte {
	s := sha256.Sum256(b)
	return [2]byte{s[0], s[1]}
}

// Encode renders the invite as SQ1-<base32>.
func (i *Invite) Encode() (string, error) {
	if len(i.Candidates) == 0 || len(i.Candidates) > MaxCandidates {
		return "", ErrInvalid
	}
	raw := make([]byte, 0, 67+MaxCandidates*19)
	raw = append(raw, i.HostKey[:]...)
	raw = append(raw, i.Secret[:]...)
	raw = append(raw, byte(len(i.Candidates)))
	for _, c := range i.Candidates {
		a := c.Addr().Unmap()
		if !validCandidate(a, c.Port()) {
			return "", ErrInvalid
		}
		if a.Is4() {
			b := a.As4()
			raw = append(raw, 4)
			raw = append(raw, b[:]...)
		} else {
			b := a.As16()
			raw = append(raw, 6)
			raw = append(raw, b[:]...)
		}
		raw = append(raw, byte(c.Port()>>8), byte(c.Port()))
	}
	sum := checksum(raw)
	raw = append(raw, sum[:]...)
	return Prefix + proto.EncodeBase32(raw), nil
}

func validCandidate(a netip.Addr, port uint16) bool {
	return port != 0 && a.IsValid() && !a.IsUnspecified() && !a.IsMulticast() && !a.Is4In6() && a.Zone() == ""
}

// Decode parses an invite code strictly: prefix, base32, checksum, bounds,
// and no trailing bytes. Case, spaces, and dashes after the prefix are ignored.
func Decode(s string) (*Invite, error) {
	if len(s) > maxCodeLen {
		return nil, ErrInvalid
	}
	s = strings.TrimSpace(s)
	if len(s) < len(Prefix) || !strings.EqualFold(s[:len(Prefix)], Prefix) {
		return nil, ErrInvalid
	}
	var b strings.Builder
	for _, r := range s[len(Prefix):] {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		if r > unicode.MaxASCII {
			return nil, ErrInvalid
		}
		b.WriteRune(r)
	}
	raw, err := proto.DecodeBase32(b.String())
	if err != nil || len(raw) < 67+7 {
		return nil, ErrInvalid
	}
	body, sum := raw[:len(raw)-2], raw[len(raw)-2:]
	want := checksum(body)
	if subtle.ConstantTimeCompare(want[:], sum) != 1 {
		return nil, ErrInvalid
	}
	inv := &Invite{}
	copy(inv.HostKey[:], body[:32])
	copy(inv.Secret[:], body[32:64])
	n := int(body[64])
	if n < 1 || n > MaxCandidates {
		return nil, ErrInvalid
	}
	rest := body[65:]
	for k := 0; k < n; k++ {
		if len(rest) < 1 {
			return nil, ErrInvalid
		}
		var a netip.Addr
		switch rest[0] {
		case 4:
			if len(rest) < 7 {
				return nil, ErrInvalid
			}
			a = netip.AddrFrom4([4]byte(rest[1:5]))
			rest = rest[5:]
		case 6:
			if len(rest) < 19 {
				return nil, ErrInvalid
			}
			a = netip.AddrFrom16([16]byte(rest[1:17]))
			rest = rest[17:]
		default:
			return nil, ErrInvalid
		}
		port := uint16(rest[0])<<8 | uint16(rest[1])
		rest = rest[2:]
		if !validCandidate(a, port) {
			return nil, ErrInvalid
		}
		inv.Candidates = append(inv.Candidates, netip.AddrPortFrom(a, port))
	}
	if len(rest) != 0 {
		return nil, ErrInvalid
	}
	return inv, nil
}
