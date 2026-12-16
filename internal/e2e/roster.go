package e2e

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"sync"
	"unicode/utf8"

	"squadvoice/internal/proto"
)

// RoomID identifies a room. The host chooses 8 random bytes.
type RoomID [8]byte

// Roster limits.
const (
	// MaxMembers is the most members a signed list can hold.
	MaxMembers = 32
	// MaxNameBytes is the longest member name.
	MaxNameBytes = proto.MaxNameBytes

	rosterFormat    = 1
	rosterHeaderLen = 1 + 8 + 4 + 32 + 32 + 1
	// rosterMemberMax is the largest encoded member: id, 2 keys, flags, name.
	rosterMemberFixed = 1 + 32 + 32 + 2 + 1
	// MaxSignedRosterLen bounds a signed roster on the wire.
	MaxSignedRosterLen = rosterHeaderLen + MaxMembers*(rosterMemberFixed+MaxNameBytes) + ed25519.SignatureSize
)

// Member is one entry of the member list.
type Member struct {
	UserID   uint8
	Identity PublicIdentity
	Name     string // canonical: what proto.SanitizeName leaves unchanged, non-empty
	Flags    uint16
}

// Roster is the host-signed member list for one epoch.
type Roster struct {
	Room    RoomID
	Epoch   uint32
	Host    PublicIdentity
	Members []Member // strictly ascending by UserID
}

// Roster errors.
var (
	// ErrRosterRoom means the roster is for another room.
	ErrRosterRoom = errors.New("e2e: roster for another room")
	// ErrRosterStale means the roster's epoch is not newer than the last one.
	ErrRosterStale = errors.New("e2e: roster epoch not newer")
	// ErrRosterHost means the roster names a different host than the pinned one.
	ErrRosterHost = errors.New("e2e: roster host is not the pinned host")
)

// validate checks the invariants the canonical encoding relies on.
func (r *Roster) validate() error {
	if !r.Host.wellFormed() || len(r.Members) > MaxMembers {
		return ErrMalformed
	}
	seenX := make(map[[32]byte]struct{}, len(r.Members))
	seenE := make(map[[32]byte]struct{}, len(r.Members))
	for i := range r.Members {
		m := &r.Members[i]
		if i > 0 && m.UserID <= r.Members[i-1].UserID {
			return ErrMalformed // not strictly ascending: duplicate or unsorted
		}
		if !m.Identity.wellFormed() || !validName(m.Name) {
			return ErrMalformed
		}
		var e [32]byte
		copy(e[:], m.Identity.Ed25519)
		if _, dup := seenX[m.Identity.X25519]; dup {
			return ErrMalformed
		}
		if _, dup := seenE[e]; dup {
			return ErrMalformed
		}
		seenX[m.Identity.X25519] = struct{}{}
		seenE[e] = struct{}{}
	}
	return nil
}

// validName accepts exactly the names proto.SanitizeName would leave alone.
func validName(s string) bool {
	return s != "" && len(s) <= MaxNameBytes && utf8.ValidString(s) && proto.SanitizeName(s) == s
}

// marshalBody returns the canonical encoding (without signature):
//
//	format(1)=1 | room(8) | epoch(4 BE) | host X25519(32) | host Ed25519(32) | count(1)
//	then per member: userID(1) | X25519(32) | Ed25519(32) | flags(2 BE) | nameLen(1) | name
func (r *Roster) marshalBody() ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	b := make([]byte, 0, MaxSignedRosterLen)
	b = append(b, rosterFormat)
	b = append(b, r.Room[:]...)
	b = binary.BigEndian.AppendUint32(b, r.Epoch)
	b = append(b, r.Host.X25519[:]...)
	b = append(b, r.Host.Ed25519...)
	b = append(b, byte(len(r.Members)))
	for i := range r.Members {
		m := &r.Members[i]
		b = append(b, m.UserID)
		b = append(b, m.Identity.X25519[:]...)
		b = append(b, m.Identity.Ed25519...)
		b = binary.BigEndian.AppendUint16(b, m.Flags)
		b = append(b, byte(len(m.Name)))
		b = append(b, m.Name...)
	}
	return b, nil
}

func rosterSigInput(body []byte) []byte {
	m := make([]byte, 0, len(LabelRoster)+len(body))
	m = append(m, LabelRoster...)
	return append(m, body...)
}

// Sign returns the signed roster: body || Ed25519(LabelRoster || body). priv
// must be the key of r.Host.
func (r *Roster) Sign(priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize ||
		!bytes.Equal(priv.Public().(ed25519.PublicKey), r.Host.Ed25519) {
		return nil, errors.New("e2e: signing key is not the roster host key")
	}
	body, err := r.marshalBody()
	if err != nil {
		return nil, err
	}
	return append(body, ed25519.Sign(priv, rosterSigInput(body))...), nil
}

// parseRosterBody decodes a roster body strictly. It does not check any
// signature.
func parseRosterBody(b []byte) (*Roster, error) {
	if len(b) < rosterHeaderLen || b[0] != rosterFormat {
		return nil, ErrMalformed
	}
	r := &Roster{}
	copy(r.Room[:], b[1:9])
	r.Epoch = binary.BigEndian.Uint32(b[9:13])
	copy(r.Host.X25519[:], b[13:45])
	r.Host.Ed25519 = bytes.Clone(b[45:77])
	count := int(b[77])
	if count > MaxMembers {
		return nil, ErrMalformed
	}
	p := b[rosterHeaderLen:]
	r.Members = make([]Member, 0, count)
	for i := 0; i < count; i++ {
		if len(p) < rosterMemberFixed {
			return nil, ErrMalformed
		}
		var m Member
		m.UserID = p[0]
		copy(m.Identity.X25519[:], p[1:33])
		m.Identity.Ed25519 = bytes.Clone(p[33:65])
		m.Flags = binary.BigEndian.Uint16(p[65:67])
		n := int(p[67])
		if n > MaxNameBytes || len(p) < rosterMemberFixed+n {
			return nil, ErrMalformed
		}
		m.Name = string(p[68 : 68+n])
		p = p[rosterMemberFixed+n:]
		r.Members = append(r.Members, m)
	}
	if len(p) != 0 {
		return nil, ErrMalformed // trailing bytes
	}
	if err := r.validate(); err != nil {
		return nil, err
	}
	// Defence in depth: the accepted bytes must be exactly what we would have
	// produced, so a value has one encoding.
	if re, err := r.marshalBody(); err != nil || !bytes.Equal(re, b) {
		return nil, ErrMalformed
	}
	return r, nil
}

// parseSignedStructure splits and structurally decodes a signed roster without
// checking the signature.
func parseSignedStructure(b []byte) (r *Roster, body, sig []byte, err error) {
	if len(b) < rosterHeaderLen+ed25519.SignatureSize || len(b) > MaxSignedRosterLen {
		return nil, nil, nil, ErrMalformed
	}
	body, sig = b[:len(b)-ed25519.SignatureSize], b[len(b)-ed25519.SignatureSize:]
	r, err = parseRosterBody(body)
	return r, body, sig, err
}

// ParseSignedRoster decodes a signed roster and verifies its signature under
// host, the pinned host identity. The roster must name that same host.
func ParseSignedRoster(b []byte, host PublicIdentity) (*Roster, error) {
	r, body, sig, err := parseSignedStructure(b)
	if err != nil {
		return nil, err
	}
	if !host.wellFormed() || !r.Host.Equal(host) {
		return nil, ErrRosterHost
	}
	if !ed25519.Verify(host.Ed25519, rosterSigInput(body), sig) {
		return nil, ErrBadSignature
	}
	return r, nil
}

// RosterTracker accepts member lists for one room from one pinned host, only
// moving forward in epoch. Epoch 0 is never accepted.
type RosterTracker struct {
	mu    sync.Mutex
	room  RoomID
	host  PublicIdentity
	epoch uint32
	last  *Roster
}

// NewRosterTracker pins the room and the host identity.
func NewRosterTracker(room RoomID, host PublicIdentity) *RosterTracker {
	host.Ed25519 = bytes.Clone(host.Ed25519)
	return &RosterTracker{room: room, host: host}
}

// Accept verifies a signed roster and, if it is for this room, signed by the
// pinned host and has an epoch strictly greater than the last accepted one,
// records and returns it.
func (t *RosterTracker) Accept(b []byte) (*Roster, error) {
	r, err := ParseSignedRoster(b, t.host)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.Room != t.room {
		return nil, ErrRosterRoom
	}
	if r.Epoch == 0 || r.Epoch <= t.epoch || r.Epoch >= AwayEpochBit {
		return nil, ErrRosterStale // never accept an epoch of the away space
	}
	t.epoch, t.last = r.Epoch, r
	return r, nil
}

// AcceptOrCurrent is Accept that also reports a roster that is exactly the one
// accepted last (a repeat) as fresh=false instead of an error. A member that
// left the host's authority because the forwarder said the owner is away uses it
// to see that the owner is back with the roster it already holds.
func (t *RosterTracker) AcceptOrCurrent(b []byte) (r *Roster, fresh bool, err error) {
	r, err = ParseSignedRoster(b, t.host)
	if err != nil {
		return nil, false, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.Room != t.room {
		return nil, false, ErrRosterRoom
	}
	if r.Epoch != 0 && t.last != nil && r.Epoch == t.epoch {
		return t.last, false, nil
	}
	if r.Epoch == 0 || r.Epoch <= t.epoch || r.Epoch >= AwayEpochBit {
		return nil, false, ErrRosterStale
	}
	t.epoch, t.last = r.Epoch, r
	return r, true, nil
}

// Epoch returns the last accepted epoch (0 if none).
func (t *RosterTracker) Epoch() uint32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.epoch
}

// Current returns the last accepted roster, or nil.
func (t *RosterTracker) Current() *Roster {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}
