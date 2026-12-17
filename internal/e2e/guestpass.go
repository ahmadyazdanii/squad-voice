package e2e

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"sync"
)

// LabelGuestPass is the signature domain of a guest pass.
const LabelGuestPass = "squadvoice e2e v2 guest pass"

// Guest pass sizes.
const (
	guestPassFixed = 1 + 8 + 8 + 4 + 32 + 32 + 1
	// MinSignedGuestPassLen and MaxSignedGuestPassLen bound a signed guest pass
	// (its length depends on the name it carries).
	MinSignedGuestPassLen = guestPassFixed + 1 + ed25519.SignatureSize
	MaxSignedGuestPassLen = guestPassFixed + MaxNameBytes + ed25519.SignatureSize
	// MaxEndedPasses is how many ended pass IDs a PassSet remembers.
	MaxEndedPasses = 1024
)

// ErrPassEnded means the pass was ended (its guest left) and is refused.
var ErrPassEnded = errors.New("e2e: guest pass has ended")

// ErrWrongGuest means the pass was issued for another device.
var ErrWrongGuest = errors.New("e2e: guest pass is for another identity")

// PassID identifies one guest pass (8 random bytes chosen by the owner).
type PassID [8]byte

// GuestPass lets a person who was allowed once stay in a relay room while the
// owner is away (design 11.7.1). It has no expiry: it ends when the guest
// leaves, which the relay and the members record in a PassSet. It carries the
// name the owner approved for the guest, so that members can show a name that
// the owner signed (and not one the relay or the guest chose) while the owner
// is away.
//
//	format(1)=1 | room(8) | pass ID(8) | issue(4 BE) | guest X25519(32) | guest Ed25519(32) | nameLen(1) | name | signature(64)
//	signature = Ed25519(owner, "squadvoice e2e v2 guest pass" || everything before it)
type GuestPass struct {
	Room RoomID
	ID   PassID
	// Issue numbers the passes the owner issued for a room, counting up from 1
	// (the counter is stored ahead of use, like the others). A registry that
	// carries MinPass kills every pass with a lower issue number for good, so the
	// owner never has to remember an ended pass for ever.
	Issue uint32
	Guest PublicIdentity
	Name  string // canonical, non-empty (as for roster members)
}

func (p *GuestPass) marshalBody() ([]byte, error) {
	if !p.Guest.wellFormed() || !validName(p.Name) || p.Issue == 0 {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, MaxSignedGuestPassLen)
	b = append(b, 1)
	b = append(b, p.Room[:]...)
	b = append(b, p.ID[:]...)
	b = binary.BigEndian.AppendUint32(b, p.Issue)
	b = append(b, p.Guest.X25519[:]...)
	b = append(b, p.Guest.Ed25519...)
	b = append(b, byte(len(p.Name)))
	return append(b, p.Name...), nil
}

// Sign returns the signed pass; owner is the room owner's signing key.
func (p *GuestPass) Sign(owner ed25519.PrivateKey) ([]byte, error) {
	if len(owner) != ed25519.PrivateKeySize {
		return nil, errors.New("e2e: bad signing key")
	}
	body, err := p.marshalBody()
	if err != nil {
		return nil, err
	}
	return append(body, ed25519.Sign(owner, signedInput(LabelGuestPass, body))...), nil
}

func parseGuestPassStructure(b []byte) (*GuestPass, []byte, []byte, error) {
	if len(b) < MinSignedGuestPassLen || len(b) > MaxSignedGuestPassLen || b[0] != 1 {
		return nil, nil, nil, ErrMalformed
	}
	n := int(b[guestPassFixed-1])
	if n == 0 || n > MaxNameBytes || len(b) != guestPassFixed+n+ed25519.SignatureSize {
		return nil, nil, nil, ErrMalformed
	}
	body, sig := b[:guestPassFixed+n], b[guestPassFixed+n:]
	p := &GuestPass{}
	copy(p.Room[:], b[1:9])
	copy(p.ID[:], b[9:17])
	p.Issue = binary.BigEndian.Uint32(b[17:21])
	copy(p.Guest.X25519[:], b[21:53])
	p.Guest.Ed25519 = bytes.Clone(b[53:85])
	p.Name = string(b[guestPassFixed : guestPassFixed+n])
	if !p.Guest.wellFormed() || !validName(p.Name) || p.Issue == 0 {
		return nil, nil, nil, ErrMalformed
	}
	return p, body, sig, nil
}

// VerifyGuestPass decodes a pass and checks that it is for room and signed by
// the owner's Ed25519 key. Whether it was ended is the PassSet's business, and
// whether the person presenting it is the guest is MatchesGuest's.
func VerifyGuestPass(b []byte, room RoomID, owner ed25519.PublicKey) (*GuestPass, error) {
	p, body, sig, err := parseGuestPassStructure(b)
	if err != nil {
		return nil, err
	}
	if len(owner) != ed25519.PublicKeySize {
		return nil, ErrWrongOwner
	}
	if p.Room != room {
		return nil, ErrWrongRoom
	}
	if !ed25519.Verify(owner, signedInput(LabelGuestPass, body), sig) {
		return nil, ErrBadSignature
	}
	return p, nil
}

// MatchesGuest reports whether id (for example the identity proven in the
// Noise session) is the one the pass was issued to.
func (p *GuestPass) MatchesGuest(id PublicIdentity) bool { return p.Guest.Equal(id) }

// PassSet remembers ended pass IDs, so an ended pass is refused afterwards. It
// keeps the newest MaxEndedPasses; beyond that the oldest entry is forgotten
// (a pass that old is only reusable if 1024 other guests have left since).
type PassSet struct {
	mu    sync.Mutex
	ended map[PassID]struct{}
	order []PassID // oldest first
	min   uint32   // passes with a lower issue number are dead for good (the registry's MinPass)
}

// NewPassSet returns an empty set.
func NewPassSet() *PassSet { return &PassSet{ended: make(map[PassID]struct{})} }

// End records that the pass has ended. Ending twice is harmless.
func (s *PassSet) End(id PassID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.ended[id]; ok {
		return
	}
	if len(s.order) >= MaxEndedPasses {
		delete(s.ended, s.order[0])
		s.order = append(s.order[:0], s.order[1:]...)
	}
	s.ended[id] = struct{}{}
	s.order = append(s.order, id)
}

// RaiseMin makes every pass with an issue number below n dead for good (the
// MinPass of a registry). It never goes back.
func (s *PassSet) RaiseMin(n uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.min = max(s.min, n)
}

// Min returns the lowest issue number that is not dead for good.
func (s *PassSet) Min() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.min
}

// Dead reports whether the pass has ended: its ID is in the set, or its issue
// number is below the minimum.
func (s *PassSet) Dead(p *GuestPass) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ended := s.ended[p.ID]
	return ended || p.Issue < s.min
}

// Ended reports whether the pass ID has ended.
func (s *PassSet) Ended(id PassID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.ended[id]
	return ok
}

// Len returns the number of remembered ended passes.
func (s *PassSet) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

// Admit verifies a presented pass for room and owner, checks that it was issued
// to guest and has not ended, and returns it.
func (s *PassSet) Admit(b []byte, room RoomID, owner ed25519.PublicKey, guest PublicIdentity) (*GuestPass, error) {
	p, err := VerifyGuestPass(b, room, owner)
	if err != nil {
		return nil, err
	}
	if !p.MatchesGuest(guest) {
		return nil, ErrWrongGuest
	}
	if s.Dead(p) {
		return nil, ErrPassEnded
	}
	return p, nil
}
