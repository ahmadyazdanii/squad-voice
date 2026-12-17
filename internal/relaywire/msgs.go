package relaywire

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"

	"squadvoice/internal/invite"
)

// Data payload types of a private relay (the transport carries them like any
// other payload; a forwarder that is not a relay ignores them). 0x20 to 0x29
// are sent by the owner (and 0x20 by the claimer), 0x2A to 0x2E by the relay
// to the owner. A relay drops every owner message that does not come from the
// owner's session, and a claim from anything but a claim session.
const (
	MsgClaim          byte = 0x20
	MsgRegisterInvite byte = 0x21
	MsgRevokeInvite   byte = 0x22
	MsgDecide         byte = 0x23
	MsgPushDoc        byte = 0x24
	MsgKick           byte = 0x25
	MsgServerMute     byte = 0x26
	MsgStopShare      byte = 0x27
	MsgStopMusic      byte = 0x28
	MsgSync           byte = 0x29

	MsgAck         byte = 0x2A
	MsgRelayStatus byte = 0x2B
	MsgWaiting     byte = 0x2C
	MsgInvites     byte = 0x2D
	MsgMembers     byte = 0x2E

	firstOwnerMsg = MsgClaim
	lastOwnerMsg  = MsgSync
	firstRelayMsg = MsgAck
	lastRelayMsg  = MsgMembers
)

// IsOwnerMsg reports whether t is a type owners (and claimers) send.
func IsOwnerMsg(t byte) bool { return t >= firstOwnerMsg && t <= lastOwnerMsg }

// IsRelayMsg reports whether t is a type a relay sends to its owner.
func IsRelayMsg(t byte) bool { return t >= firstRelayMsg && t <= lastRelayMsg }

// ErrMalformed is returned by every parser for input of the wrong shape.
var ErrMalformed = errors.New("relaywire: malformed message")

// Ack codes.
const (
	AckOK          byte = 0
	AckNotFound    byte = 1 // no such waiting person, invite or user
	AckRejected    byte = 2 // invalid, stale, not allowed, or not newer
	AckFull        byte = 3 // a limit was reached
	AckMore        byte = 4 // chunk stored, more chunks are needed
	AckUnavailable byte = 5 // the relay cannot do it now (saving failed)
)

// Decisions in a Decide message.
const (
	DecideDeny     byte = 0
	DecideOnce     byte = 1 // allow once; comes with a signed guest pass
	DecideRemember byte = 2 // allow and remember; the owner also pushes a registry
)

// Document kinds in a PushDoc message.
const (
	DocRegistry byte = 1
	DocRules    byte = 2
)

// Limits.
const (
	// MaxChunk is the most document bytes in one PushDoc message.
	MaxChunk = 1000
	// MaxChunks is the most chunks of one document (a full signed registry).
	MaxChunks = 7
	// MaxInviteTTLSeconds bounds an invite's lifetime (24 hours, as for local invites).
	MaxInviteTTLSeconds = 24 * 3600
	// MaxStatusVersion bounds the relay version string.
	MaxStatusVersion = 24
	// MaxWaitingList, MaxInviteList and MaxMemberList bound the state lists.
	MaxWaitingList = 16
	MaxInviteList  = 32
	MaxMemberList  = 32
)

// ------------------------------------------------------------------ claim

// Claim is the first message of a claim session: the new owner's room ID,
// signing key and the binding of that key to the session's X25519 key.
//
//	type(1)=0x20 | seq(2) | room(8) | ed25519(32) | binding(64)
type Claim struct {
	Seq     uint16
	Room    [8]byte
	Ed25519 [32]byte
	Binding [64]byte
}

// ClaimLen is the length of a Claim message.
const ClaimLen = 1 + 2 + 8 + 32 + 64

// BindingLen is the length of the binding signature in a Claim.
const BindingLen = 64

// AppendClaim appends the message.
func AppendClaim(dst []byte, c Claim) []byte {
	dst = append(dst, MsgClaim)
	dst = binary.BigEndian.AppendUint16(dst, c.Seq)
	dst = append(dst, c.Room[:]...)
	dst = append(dst, c.Ed25519[:]...)
	return append(dst, c.Binding[:]...)
}

// ParseClaim parses a Claim. The room ID may not be zero.
func ParseClaim(b []byte) (Claim, error) {
	var c Claim
	if len(b) != ClaimLen || b[0] != MsgClaim {
		return c, ErrMalformed
	}
	c.Seq = binary.BigEndian.Uint16(b[1:])
	copy(c.Room[:], b[3:11])
	copy(c.Ed25519[:], b[11:43])
	copy(c.Binding[:], b[43:])
	if c.Room == ([8]byte{}) || c.Ed25519 == ([32]byte{}) {
		return Claim{}, ErrMalformed
	}
	return c, nil
}

// ------------------------------------------------------------ owner control

// RegisterInvite registers an invite the owner made. The relay keeps the secret
// until it expires, is used up or revoked. ID must equal invite.ID(Secret).
//
//	type(1)=0x21 | seq(2) | id(8) | secret(32) | ttl seconds(4) | uses(1)
type RegisterInvite struct {
	Seq        uint16
	ID         [8]byte
	Secret     [32]byte
	TTLSeconds uint32
	Uses       uint8
}

// RegisterInviteLen is the length of a RegisterInvite message.
const RegisterInviteLen = 1 + 2 + 8 + 32 + 4 + 1

// AppendRegisterInvite appends the message.
func AppendRegisterInvite(dst []byte, m RegisterInvite) []byte {
	dst = append(dst, MsgRegisterInvite)
	dst = binary.BigEndian.AppendUint16(dst, m.Seq)
	dst = append(dst, m.ID[:]...)
	dst = append(dst, m.Secret[:]...)
	dst = binary.BigEndian.AppendUint32(dst, m.TTLSeconds)
	return append(dst, m.Uses)
}

// ParseRegisterInvite parses and validates a RegisterInvite.
func ParseRegisterInvite(b []byte) (RegisterInvite, error) {
	var m RegisterInvite
	if len(b) != RegisterInviteLen || b[0] != MsgRegisterInvite {
		return m, ErrMalformed
	}
	m.Seq = binary.BigEndian.Uint16(b[1:])
	copy(m.ID[:], b[3:11])
	copy(m.Secret[:], b[11:43])
	m.TTLSeconds = binary.BigEndian.Uint32(b[43:])
	m.Uses = b[47]
	if m.Secret == ([32]byte{}) || m.ID != invite.ID(m.Secret) ||
		m.TTLSeconds == 0 || m.TTLSeconds > MaxInviteTTLSeconds || m.Uses < 1 || m.Uses > invite.MaxUses {
		return RegisterInvite{}, ErrMalformed
	}
	return m, nil
}

// RevokeInvite deletes an invite: type(1)=0x22 | seq(2) | id(8).
type RevokeInvite struct {
	Seq uint16
	ID  [8]byte
}

// RevokeInviteLen is the length of a RevokeInvite message.
const RevokeInviteLen = 1 + 2 + 8

// AppendRevokeInvite appends the message.
func AppendRevokeInvite(dst []byte, m RevokeInvite) []byte {
	dst = append(dst, MsgRevokeInvite)
	dst = binary.BigEndian.AppendUint16(dst, m.Seq)
	return append(dst, m.ID[:]...)
}

// ParseRevokeInvite parses a RevokeInvite.
func ParseRevokeInvite(b []byte) (RevokeInvite, error) {
	var m RevokeInvite
	if len(b) != RevokeInviteLen || b[0] != MsgRevokeInvite {
		return m, ErrMalformed
	}
	m.Seq = binary.BigEndian.Uint16(b[1:])
	copy(m.ID[:], b[3:])
	return m, nil
}

// Decide answers a person in the waiting room. Pass is the signed guest pass
// (between MinSignedGuestPassLen and MaxSignedGuestPassLen bytes: it carries the
// guest's name) and is present exactly for DecideOnce.
//
//	type(1)=0x23 | seq(2) | waiting id(4) | decision(1) | [guest pass(151 to 182)]
type Decide struct {
	Seq      uint16
	WaitID   uint32
	Decision byte
	Pass     []byte
}

const (
	decideFixed = 1 + 2 + 4 + 1
	// MinSignedGuestPassLen and MaxSignedGuestPassLen are e2e.MinSignedGuestPassLen
	// and e2e.MaxSignedGuestPassLen; they are repeated here so that this package
	// does not depend on the cryptographic core (checked by a test).
	MinSignedGuestPassLen = 1 + 8 + 8 + 4 + 32 + 32 + 1 + 1 + ed25519.SignatureSize
	MaxSignedGuestPassLen = 1 + 8 + 8 + 4 + 32 + 32 + 1 + 32 + ed25519.SignatureSize
)

// AppendDecide appends the message.
func AppendDecide(dst []byte, m Decide) []byte {
	dst = append(dst, MsgDecide)
	dst = binary.BigEndian.AppendUint16(dst, m.Seq)
	dst = binary.BigEndian.AppendUint32(dst, m.WaitID)
	dst = append(dst, m.Decision)
	return append(dst, m.Pass...)
}

// ParseDecide parses a Decide; the pass is a copy.
func ParseDecide(b []byte) (Decide, error) {
	var m Decide
	if len(b) < decideFixed || b[0] != MsgDecide {
		return m, ErrMalformed
	}
	m.Seq = binary.BigEndian.Uint16(b[1:])
	m.WaitID = binary.BigEndian.Uint32(b[3:])
	m.Decision = b[7]
	switch m.Decision {
	case DecideDeny, DecideRemember:
		if len(b) != decideFixed {
			return Decide{}, ErrMalformed
		}
	case DecideOnce:
		if len(b) < decideFixed+MinSignedGuestPassLen || len(b) > decideFixed+MaxSignedGuestPassLen {
			return Decide{}, ErrMalformed
		}
		m.Pass = append([]byte(nil), b[decideFixed:]...)
	default:
		return Decide{}, ErrMalformed
	}
	if m.WaitID == 0 {
		return Decide{}, ErrMalformed
	}
	return m, nil
}

// PushDoc carries one chunk of a signed registry or signed rules document
// (they can be longer than a datagram). All chunks of one document have the
// same Kind, Xfer and Count; a document is complete when every index has
// arrived. The relay verifies the whole document before it uses it.
//
//	type(1)=0x24 | seq(2) | kind(1) | xfer(1) | index(1) | count(1) | chunk(1..1000)
type PushDoc struct {
	Seq   uint16
	Kind  byte
	Xfer  byte
	Index byte
	Count byte
	Chunk []byte
}

const pushDocFixed = 1 + 2 + 1 + 1 + 1 + 1

// AppendPushDoc appends the message.
func AppendPushDoc(dst []byte, m PushDoc) []byte {
	dst = append(dst, MsgPushDoc)
	dst = binary.BigEndian.AppendUint16(dst, m.Seq)
	dst = append(dst, m.Kind, m.Xfer, m.Index, m.Count)
	return append(dst, m.Chunk...)
}

// ParsePushDoc parses a PushDoc; the chunk is a copy.
func ParsePushDoc(b []byte) (PushDoc, error) {
	var m PushDoc
	if len(b) <= pushDocFixed || len(b) > pushDocFixed+MaxChunk || b[0] != MsgPushDoc {
		return m, ErrMalformed
	}
	m.Seq = binary.BigEndian.Uint16(b[1:])
	m.Kind, m.Xfer, m.Index, m.Count = b[3], b[4], b[5], b[6]
	if (m.Kind != DocRegistry && m.Kind != DocRules) || m.Count < 1 || m.Count > MaxChunks || m.Index >= m.Count {
		return PushDoc{}, ErrMalformed
	}
	m.Chunk = append([]byte(nil), b[pushDocFixed:]...)
	return m, nil
}

// Chunks splits a document into PushDoc chunks (without header).
func Chunks(doc []byte) ([][]byte, error) {
	if len(doc) == 0 || len(doc) > MaxChunk*MaxChunks {
		return nil, ErrMalformed
	}
	var out [][]byte
	for len(doc) > 0 {
		n := min(len(doc), MaxChunk)
		out = append(out, doc[:n])
		doc = doc[n:]
	}
	return out, nil
}

// UserCmd is the shape of Kick, StopShare and StopMusic: type | seq(2) | uid(1).
type UserCmd struct {
	Seq uint16
	UID uint8
}

// UserCmdLen is the length of Kick, StopShare and StopMusic.
const UserCmdLen = 1 + 2 + 1

// AppendUserCmd appends a Kick, StopShare or StopMusic (t says which).
func AppendUserCmd(dst []byte, t byte, m UserCmd) []byte {
	dst = append(dst, t)
	dst = binary.BigEndian.AppendUint16(dst, m.Seq)
	return append(dst, m.UID)
}

// ParseUserCmd parses a message of type t (MsgKick, MsgStopShare or
// MsgStopMusic). The user ID may not be zero.
func ParseUserCmd(t byte, b []byte) (UserCmd, error) {
	var m UserCmd
	if (t != MsgKick && t != MsgStopShare && t != MsgStopMusic) || len(b) != UserCmdLen || b[0] != t {
		return m, ErrMalformed
	}
	m.Seq = binary.BigEndian.Uint16(b[1:])
	m.UID = b[3]
	if m.UID == 0 {
		return UserCmd{}, ErrMalformed
	}
	return m, nil
}

// ServerMute mutes or unmutes a user for everyone: type(1)=0x26 | seq(2) | uid(1) | on(1).
type ServerMute struct {
	Seq uint16
	UID uint8
	On  bool
}

// ServerMuteLen is the length of a ServerMute message.
const ServerMuteLen = 1 + 2 + 1 + 1

// AppendServerMute appends the message.
func AppendServerMute(dst []byte, m ServerMute) []byte {
	dst = append(dst, MsgServerMute)
	dst = binary.BigEndian.AppendUint16(dst, m.Seq)
	on := byte(0)
	if m.On {
		on = 1
	}
	return append(dst, m.UID, on)
}

// ParseServerMute parses a ServerMute.
func ParseServerMute(b []byte) (ServerMute, error) {
	var m ServerMute
	if len(b) != ServerMuteLen || b[0] != MsgServerMute || b[4] > 1 || b[3] == 0 {
		return m, ErrMalformed
	}
	m.Seq = binary.BigEndian.Uint16(b[1:])
	m.UID = b[3]
	m.On = b[4] == 1
	return m, nil
}

// Sync asks the relay to send its state now: type(1)=0x29 | seq(2).
type Sync struct{ Seq uint16 }

// SyncLen is the length of a Sync message.
const SyncLen = 3

// AppendSync appends the message.
func AppendSync(dst []byte, m Sync) []byte {
	dst = append(dst, MsgSync)
	return binary.BigEndian.AppendUint16(dst, m.Seq)
}

// ParseSync parses a Sync.
func ParseSync(b []byte) (Sync, error) {
	if len(b) != SyncLen || b[0] != MsgSync {
		return Sync{}, ErrMalformed
	}
	return Sync{Seq: binary.BigEndian.Uint16(b[1:])}, nil
}

// OwnerSeq returns the sequence number of any well-formed owner message type
// without parsing the rest (every owner message has it right after the type).
func OwnerSeq(b []byte) (uint16, bool) {
	if len(b) < 3 || !IsOwnerMsg(b[0]) {
		return 0, false
	}
	return binary.BigEndian.Uint16(b[1:]), true
}

// -------------------------------------------------------- relay to owner

// Ack answers an owner message: type(1)=0x2A | seq(2) | code(1).
type Ack struct {
	Seq  uint16
	Code byte
}

// AckLen is the length of an Ack.
const AckLen = 4

// AppendAck appends the message.
func AppendAck(dst []byte, a Ack) []byte {
	dst = append(dst, MsgAck)
	dst = binary.BigEndian.AppendUint16(dst, a.Seq)
	return append(dst, a.Code)
}

// ParseAck parses an Ack.
func ParseAck(b []byte) (Ack, error) {
	if len(b) != AckLen || b[0] != MsgAck || b[3] > AckUnavailable {
		return Ack{}, ErrMalformed
	}
	return Ack{Seq: binary.BigEndian.Uint16(b[1:]), Code: b[3]}, nil
}

// Status flags.
const (
	StatusOwnerHere byte = 1 << 0 // always set when the owner receives it
	StatusLocked    byte = 1 << 1
	StatusBWCap     byte = 1 << 2 // a total bandwidth cap is set
)

// RelayStatus is the relay's own view of itself.
//
//	type(1)=0x2B | proto(1) | flags(1) | registry version(4) | rules version(4) | members(1) |
//	max members(1) | waiting(1) | invites(1) | egress kbit/s(4) | ingress kbit/s(4) |
//	uptime seconds(4) | version length(1) | version(0..24)
type RelayStatus struct {
	Proto           uint8
	Flags           byte
	RegistryVersion uint32
	RulesVersion    uint32
	Members         uint8
	MaxMembers      uint8
	Waiting         uint8
	Invites         uint8
	EgressKbps      uint32
	IngressKbps     uint32
	UptimeSeconds   uint32
	Version         string
}

const relayStatusFixed = 1 + 1 + 1 + 4 + 4 + 1 + 1 + 1 + 1 + 4 + 4 + 4 + 1

// AppendRelayStatus appends the message. A version longer than
// MaxStatusVersion is cut.
func AppendRelayStatus(dst []byte, s RelayStatus) []byte {
	v := s.Version
	if len(v) > MaxStatusVersion {
		v = v[:MaxStatusVersion]
	}
	dst = append(dst, MsgRelayStatus, s.Proto, s.Flags)
	dst = binary.BigEndian.AppendUint32(dst, s.RegistryVersion)
	dst = binary.BigEndian.AppendUint32(dst, s.RulesVersion)
	dst = append(dst, s.Members, s.MaxMembers, s.Waiting, s.Invites)
	dst = binary.BigEndian.AppendUint32(dst, s.EgressKbps)
	dst = binary.BigEndian.AppendUint32(dst, s.IngressKbps)
	dst = binary.BigEndian.AppendUint32(dst, s.UptimeSeconds)
	dst = append(dst, byte(len(v)))
	return append(dst, v...)
}

// ParseRelayStatus parses a RelayStatus. The version must be printable ASCII.
func ParseRelayStatus(b []byte) (RelayStatus, error) {
	var s RelayStatus
	if len(b) < relayStatusFixed || b[0] != MsgRelayStatus {
		return s, ErrMalformed
	}
	n := int(b[relayStatusFixed-1])
	if n > MaxStatusVersion || len(b) != relayStatusFixed+n {
		return s, ErrMalformed
	}
	s.Proto, s.Flags = b[1], b[2]
	s.RegistryVersion = binary.BigEndian.Uint32(b[3:])
	s.RulesVersion = binary.BigEndian.Uint32(b[7:])
	s.Members, s.MaxMembers, s.Waiting, s.Invites = b[11], b[12], b[13], b[14]
	s.EgressKbps = binary.BigEndian.Uint32(b[15:])
	s.IngressKbps = binary.BigEndian.Uint32(b[19:])
	s.UptimeSeconds = binary.BigEndian.Uint32(b[23:])
	for _, c := range b[relayStatusFixed:] {
		if c < 0x20 || c > 0x7E {
			return RelayStatus{}, ErrMalformed
		}
	}
	s.Version = string(b[relayStatusFixed:])
	return s, nil
}

// WaitingEntry is a person in the waiting room: the ID to Decide on, the
// user ID the relay gave them (the one their pairwise join request comes
// from) and their transport key. Names are not known to the relay.
type WaitingEntry struct {
	ID     uint32
	UID    uint8
	Key    [32]byte
	AgeSec uint16
}

const waitingEntryLen = 4 + 1 + 32 + 2

// AppendWaiting appends the waiting list (at most MaxWaitingList entries).
//
//	type(1)=0x2C | count(1) | count x { id(4) | uid(1) | key(32) | age seconds(2) }
func AppendWaiting(dst []byte, list []WaitingEntry) []byte {
	if len(list) > MaxWaitingList {
		list = list[:MaxWaitingList]
	}
	dst = append(dst, MsgWaiting, byte(len(list)))
	for _, e := range list {
		dst = binary.BigEndian.AppendUint32(dst, e.ID)
		dst = append(dst, e.UID)
		dst = append(dst, e.Key[:]...)
		dst = binary.BigEndian.AppendUint16(dst, e.AgeSec)
	}
	return dst
}

// ParseWaiting parses the waiting list.
func ParseWaiting(b []byte) ([]WaitingEntry, error) {
	if len(b) < 2 || b[0] != MsgWaiting {
		return nil, ErrMalformed
	}
	n := int(b[1])
	if n > MaxWaitingList || len(b) != 2+n*waitingEntryLen {
		return nil, ErrMalformed
	}
	out := make([]WaitingEntry, n)
	p := b[2:]
	for i := range out {
		out[i].ID = binary.BigEndian.Uint32(p)
		out[i].UID = p[4]
		copy(out[i].Key[:], p[5:37])
		out[i].AgeSec = binary.BigEndian.Uint16(p[37:])
		p = p[waitingEntryLen:]
	}
	return out, nil
}

// InviteEntry is an active invite on the relay (never its secret).
type InviteEntry struct {
	ID          [8]byte
	UsesLeft    uint8
	SecondsLeft uint32
	Reserved    bool // a device is waiting on it
}

const inviteEntryLen = 8 + 1 + 4 + 1

// AppendInvites appends the invite list (at most MaxInviteList entries).
//
//	type(1)=0x2D | count(1) | count x { id(8) | uses left(1) | seconds left(4) | reserved(1) }
func AppendInvites(dst []byte, list []InviteEntry) []byte {
	if len(list) > MaxInviteList {
		list = list[:MaxInviteList]
	}
	dst = append(dst, MsgInvites, byte(len(list)))
	for _, e := range list {
		dst = append(dst, e.ID[:]...)
		dst = append(dst, e.UsesLeft)
		dst = binary.BigEndian.AppendUint32(dst, e.SecondsLeft)
		r := byte(0)
		if e.Reserved {
			r = 1
		}
		dst = append(dst, r)
	}
	return dst
}

// ParseInvites parses the invite list.
func ParseInvites(b []byte) ([]InviteEntry, error) {
	if len(b) < 2 || b[0] != MsgInvites {
		return nil, ErrMalformed
	}
	n := int(b[1])
	if n > MaxInviteList || len(b) != 2+n*inviteEntryLen {
		return nil, ErrMalformed
	}
	out := make([]InviteEntry, n)
	p := b[2:]
	for i := range out {
		copy(out[i].ID[:], p)
		out[i].UsesLeft = p[8]
		out[i].SecondsLeft = binary.BigEndian.Uint32(p[9:])
		if p[13] > 1 {
			return nil, ErrMalformed
		}
		out[i].Reserved = p[13] == 1
		p = p[inviteEntryLen:]
	}
	return out, nil
}

// Member flags in the member list.
const (
	MemberOwner      byte = 1 << 0
	MemberGuest      byte = 1 << 1 // admitted with a guest pass or by "allow"
	MemberServerMute byte = 1 << 2
	MemberSharing    byte = 1 << 3
	MemberMusic      byte = 1 << 4
	MemberRemembered byte = 1 << 5 // in the registry
)

// MemberEntry is a user in the room: the user ID, the transport key (which
// the owner's app checks a pairwise channel against) and flags.
type MemberEntry struct {
	UID   uint8
	Key   [32]byte
	Flags byte
}

const memberEntryLen = 1 + 32 + 1

// AppendMembers appends the member list (at most MaxMemberList entries).
//
//	type(1)=0x2E | count(1) | count x { uid(1) | key(32) | flags(1) }
func AppendMembers(dst []byte, list []MemberEntry) []byte {
	if len(list) > MaxMemberList {
		list = list[:MaxMemberList]
	}
	dst = append(dst, MsgMembers, byte(len(list)))
	for _, e := range list {
		dst = append(dst, e.UID)
		dst = append(dst, e.Key[:]...)
		dst = append(dst, e.Flags)
	}
	return dst
}

// ParseMembers parses the member list.
func ParseMembers(b []byte) ([]MemberEntry, error) {
	if len(b) < 2 || b[0] != MsgMembers {
		return nil, ErrMalformed
	}
	n := int(b[1])
	if n > MaxMemberList || len(b) != 2+n*memberEntryLen {
		return nil, ErrMalformed
	}
	out := make([]MemberEntry, n)
	p := b[2:]
	for i := range out {
		out[i].UID = p[0]
		copy(out[i].Key[:], p[1:33])
		out[i].Flags = p[33]
		if out[i].UID == 0 {
			return nil, ErrMalformed
		}
		p = p[memberEntryLen:]
	}
	return out, nil
}
