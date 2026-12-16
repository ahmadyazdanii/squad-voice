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
const Prefix = "SQ2-"

// OldPrefix starts the invite codes of protocol v1. A v2 app cannot use them;
// Decode tells them apart from garbage with ErrOldVersion.
const OldPrefix = "SQ1-"

// ModeLocal is the invite mode of a room hosted on the host's own PC.
const ModeLocal = 0

// ModeRelay is the invite mode of a room on a private relay (docs/12): the
// forwarder key is the relay's, the candidates are the relay's addresses and the
// host keys are the owner's.
const ModeRelay = 1

// MaxCandidates is the largest number of candidate addresses in an invite.
const MaxCandidates = 8

// maxCodeLen bounds what Decode will look at (138 + 8*19 + 2 raw bytes in base32,
// plus separators the user may have pasted).
//
// Raw layout: mode(1) forwarder X25519(32) host Ed25519(32) host device
// X25519(32) room ID(8) secret(32) count(1) candidates checksum(2).
const fixedLen = 1 + 32 + 32 + 32 + 8 + 32 + 1
const maxCodeLen = 1024

// ErrInvalid is returned for any malformed invite code. It deliberately does
// not say which part was wrong.
var ErrInvalid = errors.New("invite: invalid code")

// ErrOldVersion is returned for an invite code of protocol v1 (SQ1-).
var ErrOldVersion = errors.New("invite: from an older version of SquadVoice")

// Invite is the decoded content of an invite code.
type Invite struct {
	Mode byte
	// HostKey is the X25519 key of the forwarder the member connects to (its
	// Noise static key and the key mac1 is made with).
	HostKey [32]byte
	// HostSign is the Ed25519 key of the room authority, pinned by the member.
	HostSign [32]byte
	// HostDevice is the X25519 key of the host's device, the responder of the
	// member's pairwise channel to the host.
	HostDevice [32]byte
	// Room is the room ID the host chose.
	Room       [8]byte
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
	if i.Mode > ModeRelay || i.HostSign == ([32]byte{}) || i.HostDevice == ([32]byte{}) {
		return "", ErrInvalid
	}
	raw := make([]byte, 0, fixedLen+MaxCandidates*19+2)
	raw = append(raw, i.Mode)
	raw = append(raw, i.HostKey[:]...)
	raw = append(raw, i.HostSign[:]...)
	raw = append(raw, i.HostDevice[:]...)
	raw = append(raw, i.Room[:]...)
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
	if len(s) >= len(OldPrefix) && strings.EqualFold(s[:len(OldPrefix)], OldPrefix) {
		return nil, ErrOldVersion
	}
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
	if err != nil || len(raw) < fixedLen+7+2 {
		return nil, ErrInvalid
	}
	body, sum := raw[:len(raw)-2], raw[len(raw)-2:]
	want := checksum(body)
	if subtle.ConstantTimeCompare(want[:], sum) != 1 {
		return nil, ErrInvalid
	}
	inv := &Invite{Mode: body[0]}
	if inv.Mode > ModeRelay {
		return nil, ErrInvalid
	}
	copy(inv.HostKey[:], body[1:33])
	copy(inv.HostSign[:], body[33:65])
	copy(inv.HostDevice[:], body[65:97])
	copy(inv.Room[:], body[97:105])
	copy(inv.Secret[:], body[105:137])
	if inv.HostKey == ([32]byte{}) || inv.HostSign == ([32]byte{}) || inv.HostDevice == ([32]byte{}) {
		return nil, ErrInvalid
	}
	n := int(body[137])
	if n < 1 || n > MaxCandidates {
		return nil, ErrInvalid
	}
	rest := body[138:]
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
