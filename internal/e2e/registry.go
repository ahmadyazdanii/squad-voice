package e2e

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"sync"
)

// Signed documents of the owner of a relay room (design 11.7.1): the member
// registry, the room rules and the relay move. All three are signed with the
// owner's device Ed25519 key under their own domain label, carry the room ID
// (so a document of one room is no document of another) and a version number
// that only moves forward.

// Domain labels of the owner-signed documents.
const (
	LabelRegistry  = "squadvoice e2e v2 registry"
	LabelRules     = "squadvoice e2e v2 rules"
	LabelRelayMove = "squadvoice e2e v2 relay move"
)

// Version errors shared by the trackers.
var (
	// ErrVersionStale means the document's version is not newer than the
	// newest one already accepted (no rollback).
	ErrVersionStale = errors.New("e2e: version not newer")
	// ErrWrongRoom means the document is for another room.
	ErrWrongRoom = errors.New("e2e: document for another room")
	// ErrWrongOwner means the document names another owner than the pinned one.
	ErrWrongOwner = errors.New("e2e: document owner is not the pinned owner")
)

// ---------------------------------------------------------------- registry

// Registry limits and flags.
const (
	// MaxRegistryEntries is the most remembered members a registry holds.
	MaxRegistryEntries = 64
	// RegistryCanJoinWithoutOwner (flag bit 0) lets the member join the relay
	// room while the owner is away.
	RegistryCanJoinWithoutOwner uint16 = 1 << 0

	// MaxEndedPassesInRegistry is how many ended guest pass IDs a registry
	// carries (the newest ones, oldest first).
	MaxEndedPassesInRegistry = 64

	registryFormat     = 1
	registryHeaderLen  = 1 + 8 + 4 + 32 + 32 + 1
	registryEntryFixed = 32 + 32 + 2 + 1
	// MaxSignedRegistry is 6995 bytes: it fits 7 chunks of 1000 and the pairwise limit.
	MaxSignedRegistry   = registryHeaderLen + MaxRegistryEntries*(registryEntryFixed+MaxNameBytes) + 4 + 1 + MaxEndedPassesInRegistry*8 + ed25519.SignatureSize
	registryMinSignedSz = registryHeaderLen + 4 + 1 + ed25519.SignatureSize
)

// RegistryEntry is one remembered member.
type RegistryEntry struct {
	Identity PublicIdentity
	Name     string // canonical, as for roster members
	Flags    uint16
}

// Registry is the owner-signed list of remembered members.
type Registry struct {
	Room    RoomID
	Version uint32
	Owner   PublicIdentity
	Entries []RegistryEntry // strictly ascending by Identity.X25519
	// Ended are the IDs of guest passes the owner ended (a guest that was kicked
	// or left), in the order they ended, oldest first, no duplicates, at most
	// MaxEndedPassesInRegistry. Everybody who holds this registry refuses them.
	// MinPass is the lowest issue number of a guest pass that is still alive: every
	// pass with a lower number is dead for good, whatever Ended says. The owner
	// sets it to the lowest issue number of a live pass (the next number to be
	// issued if there is none) and keeps in Ended only passes at or above it.
	MinPass uint32
	Ended   []PassID
}

func (r *Registry) validate() error {
	if !r.Owner.wellFormed() || len(r.Entries) > MaxRegistryEntries || len(r.Ended) > MaxEndedPassesInRegistry {
		return ErrMalformed
	}
	seenP := make(map[PassID]struct{}, len(r.Ended))
	for _, id := range r.Ended {
		if _, dup := seenP[id]; dup {
			return ErrMalformed
		}
		seenP[id] = struct{}{}
	}
	seenE := make(map[[32]byte]struct{}, len(r.Entries))
	for i := range r.Entries {
		e := &r.Entries[i]
		if !e.Identity.wellFormed() || !validName(e.Name) {
			return ErrMalformed
		}
		if i > 0 && bytes.Compare(e.Identity.X25519[:], r.Entries[i-1].Identity.X25519[:]) <= 0 {
			return ErrMalformed // unsorted or duplicate X25519 key
		}
		var ed [32]byte
		copy(ed[:], e.Identity.Ed25519)
		if _, dup := seenE[ed]; dup {
			return ErrMalformed
		}
		seenE[ed] = struct{}{}
	}
	return nil
}

// marshalBody is the canonical encoding without signature:
//
//	format(1)=1 | room(8) | version(4 BE) | owner X25519(32) | owner Ed25519(32) | count(1)
//	then per entry: X25519(32) | Ed25519(32) | flags(2 BE) | nameLen(1) | name
//	then minPass(4 BE) | endedCount(1) | endedCount x pass ID(8), oldest first
func (r *Registry) marshalBody() ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	b := make([]byte, 0, MaxSignedRegistry)
	b = append(b, registryFormat)
	b = append(b, r.Room[:]...)
	b = binary.BigEndian.AppendUint32(b, r.Version)
	b = append(b, r.Owner.X25519[:]...)
	b = append(b, r.Owner.Ed25519...)
	b = append(b, byte(len(r.Entries)))
	for i := range r.Entries {
		e := &r.Entries[i]
		b = append(b, e.Identity.X25519[:]...)
		b = append(b, e.Identity.Ed25519...)
		b = binary.BigEndian.AppendUint16(b, e.Flags)
		b = append(b, byte(len(e.Name)))
		b = append(b, e.Name...)
	}
	b = binary.BigEndian.AppendUint32(b, r.MinPass)
	b = append(b, byte(len(r.Ended)))
	for _, id := range r.Ended {
		b = append(b, id[:]...)
	}
	return b, nil
}

func signedInput(label string, body []byte) []byte {
	m := make([]byte, 0, len(label)+len(body))
	m = append(m, label...)
	return append(m, body...)
}

// Sign returns body || Ed25519(LabelRegistry || body). priv must be the owner's key.
func (r *Registry) Sign(priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize || !bytes.Equal(priv.Public().(ed25519.PublicKey), r.Owner.Ed25519) {
		return nil, errors.New("e2e: signing key is not the registry owner key")
	}
	body, err := r.marshalBody()
	if err != nil {
		return nil, err
	}
	return append(body, ed25519.Sign(priv, signedInput(LabelRegistry, body))...), nil
}

func parseRegistryBody(b []byte) (*Registry, error) {
	if len(b) < registryHeaderLen || b[0] != registryFormat {
		return nil, ErrMalformed
	}
	r := &Registry{}
	copy(r.Room[:], b[1:9])
	r.Version = binary.BigEndian.Uint32(b[9:13])
	copy(r.Owner.X25519[:], b[13:45])
	r.Owner.Ed25519 = bytes.Clone(b[45:77])
	count := int(b[77])
	if count > MaxRegistryEntries {
		return nil, ErrMalformed
	}
	p := b[registryHeaderLen:]
	r.Entries = make([]RegistryEntry, 0, count)
	for i := 0; i < count; i++ {
		if len(p) < registryEntryFixed {
			return nil, ErrMalformed
		}
		var e RegistryEntry
		copy(e.Identity.X25519[:], p[0:32])
		e.Identity.Ed25519 = bytes.Clone(p[32:64])
		e.Flags = binary.BigEndian.Uint16(p[64:66])
		n := int(p[66])
		if n > MaxNameBytes || len(p) < registryEntryFixed+n {
			return nil, ErrMalformed
		}
		e.Name = string(p[67 : 67+n])
		p = p[registryEntryFixed+n:]
		r.Entries = append(r.Entries, e)
	}
	if len(p) < 5 {
		return nil, ErrMalformed
	}
	r.MinPass = binary.BigEndian.Uint32(p)
	p = p[4:]
	ne := int(p[0])
	if ne > MaxEndedPassesInRegistry || len(p) != 1+8*ne {
		return nil, ErrMalformed
	}
	for i := 0; i < ne; i++ {
		var id PassID
		copy(id[:], p[1+8*i:])
		r.Ended = append(r.Ended, id)
	}

	if err := r.validate(); err != nil {
		return nil, err
	}
	if re, err := r.marshalBody(); err != nil || !bytes.Equal(re, b) {
		return nil, ErrMalformed
	}
	return r, nil
}

func parseSignedRegistryStructure(b []byte) (r *Registry, body, sig []byte, err error) {
	if len(b) < registryMinSignedSz || len(b) > MaxSignedRegistry {
		return nil, nil, nil, ErrMalformed
	}
	body, sig = b[:len(b)-ed25519.SignatureSize], b[len(b)-ed25519.SignatureSize:]
	r, err = parseRegistryBody(body)
	return r, body, sig, err
}

// ParseSignedRegistry decodes a signed registry and verifies it under the
// pinned owner identity.
func ParseSignedRegistry(b []byte, owner PublicIdentity) (*Registry, error) {
	r, body, sig, err := parseSignedRegistryStructure(b)
	if err != nil {
		return nil, err
	}
	if !owner.wellFormed() || !r.Owner.Equal(owner) {
		return nil, ErrWrongOwner
	}
	if !ed25519.Verify(owner.Ed25519, signedInput(LabelRegistry, body), sig) {
		return nil, ErrBadSignature
	}
	return r, nil
}

// Find returns the entry for an X25519 key.
func (r *Registry) Find(x25519 [32]byte) (RegistryEntry, bool) {
	for _, e := range r.Entries {
		if e.Identity.X25519 == x25519 {
			return e, true
		}
	}
	return RegistryEntry{}, false
}

// RegistryTracker accepts registries of one room from one pinned owner and
// never goes back to a lower or equal version. Version 0 is never accepted.
type RegistryTracker struct {
	mu      sync.Mutex
	room    RoomID
	owner   PublicIdentity
	version uint32
	last    *Registry
}

// NewRegistryTracker pins the room and the owner identity.
func NewRegistryTracker(room RoomID, owner PublicIdentity) *RegistryTracker {
	owner.Ed25519 = bytes.Clone(owner.Ed25519)
	return &RegistryTracker{room: room, owner: owner}
}

// Accept verifies a signed registry and records it if it is for this room,
// signed by the pinned owner and strictly newer than the last accepted one.
func (t *RegistryTracker) Accept(b []byte) (*Registry, error) {
	r, err := ParseSignedRegistry(b, t.owner)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.Room != t.room {
		return nil, ErrWrongRoom
	}
	if r.Version == 0 || r.Version <= t.version {
		return nil, ErrVersionStale
	}
	t.version, t.last = r.Version, r
	return r, nil
}

// Version returns the newest accepted version (0 if none).
func (t *RegistryTracker) Version() uint32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.version
}

// Current returns the newest accepted registry, or nil.
func (t *RegistryTracker) Current() *Registry {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

// ------------------------------------------------------------------- rules

// Policy says who may do something (share the screen, play music).
type Policy uint8

// Policies. Design 11.7.1 names the rules but not their values; these three
// are what the phase 1 spec fixes (see the report).
const (
	PolicyEveryone  Policy = 0 // every member
	PolicyOwnerOnly Policy = 1 // only the owner
	PolicyNobody    Policy = 2 // nobody
)

func (p Policy) valid() bool { return p <= PolicyNobody }

const (
	rulesFormat    = 1
	rulesBodyLen   = 1 + 8 + 4 + 32 + 32 + 1 + 1 + 4 + 1
	SignedRulesLen = rulesBodyLen + ed25519.SignatureSize
)

// Rules are the owner-signed room rules.
type Rules struct {
	Room           RoomID
	Version        uint32
	Owner          PublicIdentity
	Share          Policy
	Music          Policy
	VideoLimitKbps uint32 // video upload limit in kbit/s; 0 = automatic
	Locked         bool   // no new people may join
}

func (r *Rules) marshalBody() ([]byte, error) {
	if !r.Owner.wellFormed() || !r.Share.valid() || !r.Music.valid() {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, SignedRulesLen)
	b = append(b, rulesFormat)
	b = append(b, r.Room[:]...)
	b = binary.BigEndian.AppendUint32(b, r.Version)
	b = append(b, r.Owner.X25519[:]...)
	b = append(b, r.Owner.Ed25519...)
	b = append(b, byte(r.Share), byte(r.Music))
	b = binary.BigEndian.AppendUint32(b, r.VideoLimitKbps)
	lock := byte(0)
	if r.Locked {
		lock = 1
	}
	return append(b, lock), nil
}

// Sign returns body || Ed25519(LabelRules || body):
//
//	format(1)=1 | room(8) | version(4) | owner X25519(32) | owner Ed25519(32) |
//	share policy(1) | music policy(1) | video limit kbit/s (4) | lock(1) | signature(64)
func (r *Rules) Sign(priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize || !bytes.Equal(priv.Public().(ed25519.PublicKey), r.Owner.Ed25519) {
		return nil, errors.New("e2e: signing key is not the rules owner key")
	}
	body, err := r.marshalBody()
	if err != nil {
		return nil, err
	}
	return append(body, ed25519.Sign(priv, signedInput(LabelRules, body))...), nil
}

func parseRulesBody(b []byte) (*Rules, error) {
	if len(b) != rulesBodyLen || b[0] != rulesFormat {
		return nil, ErrMalformed
	}
	r := &Rules{}
	copy(r.Room[:], b[1:9])
	r.Version = binary.BigEndian.Uint32(b[9:13])
	copy(r.Owner.X25519[:], b[13:45])
	r.Owner.Ed25519 = bytes.Clone(b[45:77])
	r.Share, r.Music = Policy(b[77]), Policy(b[78])
	r.VideoLimitKbps = binary.BigEndian.Uint32(b[79:83])
	switch b[83] {
	case 0:
	case 1:
		r.Locked = true
	default:
		return nil, ErrMalformed
	}
	if re, err := r.marshalBody(); err != nil || !bytes.Equal(re, b) {
		return nil, ErrMalformed
	}
	return r, nil
}

func parseSignedRulesStructure(b []byte) (r *Rules, body, sig []byte, err error) {
	if len(b) != SignedRulesLen {
		return nil, nil, nil, ErrMalformed
	}
	body, sig = b[:rulesBodyLen], b[rulesBodyLen:]
	r, err = parseRulesBody(body)
	return r, body, sig, err
}

// ParseSignedRules decodes signed rules and verifies them under the pinned owner.
func ParseSignedRules(b []byte, owner PublicIdentity) (*Rules, error) {
	r, body, sig, err := parseSignedRulesStructure(b)
	if err != nil {
		return nil, err
	}
	if !owner.wellFormed() || !r.Owner.Equal(owner) {
		return nil, ErrWrongOwner
	}
	if !ed25519.Verify(owner.Ed25519, signedInput(LabelRules, body), sig) {
		return nil, ErrBadSignature
	}
	return r, nil
}

// RulesTracker accepts rules of one room from one pinned owner, never going
// back to a lower or equal version. Version 0 is never accepted.
type RulesTracker struct {
	mu      sync.Mutex
	room    RoomID
	owner   PublicIdentity
	version uint32
	last    *Rules
}

// NewRulesTracker pins the room and the owner identity.
func NewRulesTracker(room RoomID, owner PublicIdentity) *RulesTracker {
	owner.Ed25519 = bytes.Clone(owner.Ed25519)
	return &RulesTracker{room: room, owner: owner}
}

// Accept verifies signed rules and records them if valid, for this room and
// strictly newer than the last accepted version.
func (t *RulesTracker) Accept(b []byte) (*Rules, error) {
	r, err := ParseSignedRules(b, t.owner)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.Room != t.room {
		return nil, ErrWrongRoom
	}
	if r.Version == 0 || r.Version <= t.version {
		return nil, ErrVersionStale
	}
	t.version, t.last = r.Version, r
	return r, nil
}

// Version returns the newest accepted version (0 if none).
func (t *RulesTracker) Version() uint32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.version
}

// Current returns the newest accepted rules, or nil.
func (t *RulesTracker) Current() *Rules {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

// -------------------------------------------------------------- relay move

// MaxRelayAddress bounds the binary SQR1 address inside a RelayMove.
const MaxRelayAddress = 255

// MsgRelayMove is the pairwise message type of a signed relay-address move.
const MsgRelayMove byte = 7

// RelayMove tells members to use another relay for a room (design 11.7.2). The
// signature covers the room too, so a move for one room cannot be replayed for
// another room of the same owner.
//
//	type(1)=7 | room(8) | version(4 BE) | addrLen(1) | address | signature(64)
//	signature = Ed25519(owner, "squadvoice e2e v2 relay move" | room | version | addrLen | address)
type RelayMove struct {
	Room    RoomID
	Version uint32
	Address []byte // the decoded SQR1 address bytes, 1..255 bytes
}

const relayMoveFixed = 1 + 8 + 4 + 1

func (m *RelayMove) signedPart() ([]byte, error) {
	if len(m.Address) == 0 || len(m.Address) > MaxRelayAddress {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, 13+len(m.Address))
	b = append(b, m.Room[:]...)
	b = binary.BigEndian.AppendUint32(b, m.Version)
	b = append(b, byte(len(m.Address)))
	return append(b, m.Address...), nil
}

// Sign makes the signed pairwise message.
func (m *RelayMove) Sign(owner ed25519.PrivateKey) ([]byte, error) {
	if len(owner) != ed25519.PrivateKeySize {
		return nil, errors.New("e2e: bad signing key")
	}
	part, err := m.signedPart()
	if err != nil {
		return nil, err
	}
	b := append([]byte{MsgRelayMove}, part...)
	return append(b, ed25519.Sign(owner, signedInput(LabelRelayMove, part))...), nil
}

// DecodeRelayMove parses a RelayMove structurally; it does not check the
// signature (see Verify).
func DecodeRelayMove(b []byte) (*RelayMove, error) {
	if len(b) < relayMoveFixed+1+ed25519.SignatureSize || b[0] != MsgRelayMove {
		return nil, ErrMalformed
	}
	n := int(b[relayMoveFixed-1])
	if n == 0 || len(b) != relayMoveFixed+n+ed25519.SignatureSize {
		return nil, ErrMalformed
	}
	m := &RelayMove{Version: binary.BigEndian.Uint32(b[9:13]), Address: bytes.Clone(b[relayMoveFixed : relayMoveFixed+n])}
	copy(m.Room[:], b[1:9])
	return m, nil
}

// VerifyRelayMove decodes b and checks that it is for room and signed by owner.
func VerifyRelayMove(b []byte, room RoomID, owner ed25519.PublicKey) (*RelayMove, error) {
	m, err := DecodeRelayMove(b)
	if err != nil {
		return nil, err
	}
	if len(owner) != ed25519.PublicKeySize {
		return nil, ErrWrongOwner
	}
	if m.Room != room {
		return nil, ErrWrongRoom
	}
	part, err := m.signedPart()
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(owner, signedInput(LabelRelayMove, part), b[len(b)-ed25519.SignatureSize:]) {
		return nil, ErrBadSignature
	}
	return m, nil
}

// RelayMoveTracker accepts verified moves for one room, newest version only.
type RelayMoveTracker struct {
	mu      sync.Mutex
	room    RoomID
	owner   ed25519.PublicKey
	version uint32
}

// NewRelayMoveTracker pins the room and the owner's Ed25519 key.
func NewRelayMoveTracker(room RoomID, owner ed25519.PublicKey) *RelayMoveTracker {
	return &RelayMoveTracker{room: room, owner: bytes.Clone(owner)}
}

// NewRelayMoveTrackerAt is NewRelayMoveTracker that already holds version: a
// member that saved the last move it accepted refuses anything not newer after
// a restart.
func NewRelayMoveTrackerAt(room RoomID, owner ed25519.PublicKey, version uint32) *RelayMoveTracker {
	t := NewRelayMoveTracker(room, owner)
	t.version = version
	return t
}

// Accept verifies b and returns the move if its version is strictly newer than
// the last accepted. Version 0 is never accepted.
func (t *RelayMoveTracker) Accept(b []byte) (*RelayMove, error) {
	m, err := VerifyRelayMove(b, t.room, t.owner)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.Version == 0 || m.Version <= t.version {
		return nil, ErrVersionStale
	}
	t.version = m.Version
	return m, nil
}

// EndsPass reports whether the registry ends the guest pass: the pass is below
// MinPass, or its ID is listed.
func (r *Registry) EndsPass(p *GuestPass) bool {
	if p.Issue < r.MinPass {
		return true
	}
	for _, id := range r.Ended {
		if id == p.ID {
			return true
		}
	}
	return false
}
