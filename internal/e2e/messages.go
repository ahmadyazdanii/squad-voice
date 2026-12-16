package e2e

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
)

// Pairwise message types. A pairwise plaintext is one type byte followed by a
// fixed layout; every decoder demands the exact length.
const (
	MsgJoinRequest  byte = 1 // member -> host, first message on the IK channel
	MsgRosterUpdate byte = 2 // host -> member: the signed member list
	MsgSenderKey    byte = 3 // member -> member: room sender key
	MsgShareKey     byte = 4 // sharer -> watcher: share key
	MsgWatchRequest byte = 5 // watcher -> sharer
	MsgWatchStop    byte = 6 // watcher -> sharer
	// MsgRelayMove (7) is defined with the other owner-signed documents.
	MsgHostHello    byte = 8 // host -> member: the host's signing key and room ID
	MsgHelloRequest byte = 9 // member -> host: send me a HostHello
)

// PairMessageType returns the type byte of a pairwise plaintext.
func PairMessageType(b []byte) (byte, bool) {
	if len(b) == 0 {
		return 0, false
	}
	return b[0], true
}

// JoinRequest is the first message a joining member sends the host over the IK
// channel: its identity, the binding proving the two keys belong together, and
// the name it asks for.
//
//	type(1)=1 | X25519(32) | Ed25519(32) | binding(64) | nameLen(1) | name
type JoinRequest struct {
	Identity PublicIdentity
	Binding  [BindingLen]byte
	Name     string
}

const joinFixedLen = 1 + 32 + 32 + BindingLen + 1

// NewJoinRequest builds a join request for a device. name must already be
// canonical (see proto.SanitizeName; the empty name is proto.DefaultName).
func NewJoinRequest(sign ed25519.PrivateKey, x25519 [32]byte, name string) (*JoinRequest, error) {
	sig, err := Bind(sign, x25519)
	if err != nil {
		return nil, err
	}
	j := &JoinRequest{
		Identity: PublicIdentity{X25519: x25519, Ed25519: bytes.Clone(sign.Public().(ed25519.PublicKey))},
		Name:     name,
	}
	copy(j.Binding[:], sig)
	return j, nil
}

// Marshal encodes the request.
func (j *JoinRequest) Marshal() ([]byte, error) {
	if !j.Identity.wellFormed() || !validName(j.Name) {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, joinFixedLen+len(j.Name))
	b = append(b, MsgJoinRequest)
	b = append(b, j.Identity.X25519[:]...)
	b = append(b, j.Identity.Ed25519...)
	b = append(b, j.Binding[:]...)
	b = append(b, byte(len(j.Name)))
	return append(b, j.Name...), nil
}

// DecodeJoinRequest parses a join request and verifies its binding. The caller
// must still check Identity.X25519 against the key of the Noise channel it
// arrived on (PairChannel.RemoteStatic).
func DecodeJoinRequest(b []byte) (*JoinRequest, error) {
	if len(b) < joinFixedLen || b[0] != MsgJoinRequest {
		return nil, ErrMalformed
	}
	n := int(b[joinFixedLen-1])
	if n > MaxNameBytes || len(b) != joinFixedLen+n {
		return nil, ErrMalformed
	}
	j := &JoinRequest{Name: string(b[joinFixedLen:])}
	copy(j.Identity.X25519[:], b[1:33])
	j.Identity.Ed25519 = bytes.Clone(b[33:65])
	copy(j.Binding[:], b[65:65+BindingLen])
	if !validName(j.Name) || !VerifyBinding(j.Identity, j.Binding[:]) {
		return nil, ErrMalformed
	}
	return j, nil
}

// MarshalRosterUpdate wraps a signed roster (as returned by Roster.Sign).
func MarshalRosterUpdate(signed []byte) ([]byte, error) {
	if _, _, _, err := parseSignedStructure(signed); err != nil {
		return nil, err
	}
	return append([]byte{MsgRosterUpdate}, signed...), nil
}

// DecodeRosterUpdate returns the signed roster bytes inside a RosterUpdate,
// after checking that they are structurally valid. The signature is checked by
// RosterTracker.Accept, which also enforces room, host and epoch.
func DecodeRosterUpdate(b []byte) ([]byte, error) {
	if len(b) < 1 || b[0] != MsgRosterUpdate {
		return nil, ErrMalformed
	}
	if _, _, _, err := parseSignedStructure(b[1:]); err != nil {
		return nil, err
	}
	return bytes.Clone(b[1:]), nil
}

// ErrSenderMismatch means a key message names another sender than the one the
// pairwise channel belongs to. A forwarder that swaps user IDs can only cause
// this (and so decryption failures), never make a member accept a key under
// another member's identity.
var ErrSenderMismatch = errors.New("e2e: key message sender does not match the channel")

// MarshalSenderKey encodes a room sender key for the pairwise channel, bound to
// the sender's user ID:
//
//	type(1)=3 | sender userID(1) | class(1) | epoch(4 BE) | keyID(1) | key(32)
func MarshalSenderKey(sender uint8, k SenderKey) ([]byte, error) {
	if k.Class != ClassRoom || k.Secret == [32]byte{} {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, 40)
	b = append(b, MsgSenderKey, sender, byte(k.Class))
	b = binary.BigEndian.AppendUint32(b, k.Epoch)
	b = append(b, k.KeyID)
	return append(b, k.Secret[:]...), nil
}

// DecodeSenderKey parses a SenderKey message received on the pairwise channel
// that belongs to user channelPeer (as known to the caller from the verified
// registry or roster). A message naming any other sender is refused with
// ErrSenderMismatch. Only the room class is valid here; share keys travel in
// ShareKey messages.
func DecodeSenderKey(b []byte, channelPeer uint8) (SenderKey, error) {
	var k SenderKey
	if len(b) != 40 || b[0] != MsgSenderKey || Class(b[2]) != ClassRoom {
		return k, ErrMalformed
	}
	if b[1] != channelPeer {
		return k, ErrSenderMismatch
	}
	k.Class = ClassRoom
	k.Epoch = binary.BigEndian.Uint32(b[3:7])
	k.KeyID = b[7]
	copy(k.Secret[:], b[8:])
	if k.Secret == [32]byte{} {
		return SenderKey{}, ErrMalformed
	}
	return k, nil
}

// SenderKeySender returns the sender user ID a SenderKey message claims,
// without trusting it (for routing the message to the right channel in tests
// and diagnostics).
func SenderKeySender(b []byte) (uint8, bool) {
	if len(b) != 40 || b[0] != MsgSenderKey {
		return 0, false
	}
	return b[1], true
}

// MarshalShareKey encodes a share key for one watcher:
//
//	type(1)=4 | sharer userID(1) | share epoch(4 BE) | keyID(1) | key(32)
func MarshalShareKey(sharer uint8, k SenderKey) ([]byte, error) {
	if k.Class != ClassShare || k.Secret == [32]byte{} {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, 39)
	b = append(b, MsgShareKey, sharer)
	b = binary.BigEndian.AppendUint32(b, k.Epoch)
	b = append(b, k.KeyID)
	return append(b, k.Secret[:]...), nil
}

// DecodeShareKey parses a ShareKey message received on the pairwise channel of
// user channelPeer; a message naming another sharer is refused with
// ErrSenderMismatch (a share key only ever comes from the sharer itself).
func DecodeShareKey(b []byte, channelPeer uint8) (sharer uint8, k SenderKey, err error) {
	if len(b) != 39 || b[0] != MsgShareKey {
		return 0, SenderKey{}, ErrMalformed
	}
	if b[1] != channelPeer {
		return 0, SenderKey{}, ErrSenderMismatch
	}
	k.Class = ClassShare
	sharer = b[1]
	k.Epoch = binary.BigEndian.Uint32(b[2:6])
	k.KeyID = b[6]
	copy(k.Secret[:], b[7:])
	if k.Secret == [32]byte{} {
		return 0, SenderKey{}, ErrMalformed
	}
	return sharer, k, nil
}

// MarshalWatchRequest asks a sharer for its share key: type(1)=5 | sharer(1).
func MarshalWatchRequest(sharer uint8) []byte { return []byte{MsgWatchRequest, sharer} }

// MarshalWatchStop tells a sharer we stopped watching: type(1)=6 | sharer(1).
func MarshalWatchStop(sharer uint8) []byte { return []byte{MsgWatchStop, sharer} }

// DecodeWatchRequest parses a WatchRequest.
func DecodeWatchRequest(b []byte) (sharer uint8, err error) { return decodeWatch(b, MsgWatchRequest) }

// DecodeWatchStop parses a WatchStop.
func DecodeWatchStop(b []byte) (sharer uint8, err error) { return decodeWatch(b, MsgWatchStop) }

func decodeWatch(b []byte, typ byte) (uint8, error) {
	if len(b) != 2 || b[0] != typ {
		return 0, ErrMalformed
	}
	return b[1], nil
}

// HostHello is how a member that knows only the host's device key (a room saved
// by protocol v1, docs/11 section 11.7.2) learns the host's signing key and the
// room ID: the host sends it over the pairwise channel to its device key, and
// the member checks the binding of the two keys against the device key it has
// pinned. It is only ever sent on a channel whose peer key was authenticated by
// Noise; the binding alone proves nothing about the X25519 key's holder.
//
//	type(1)=8 | Ed25519(32) | binding(64) | room(8)
const hostHelloLen = 1 + 32 + BindingLen + 8

// NewHostHello builds the host's hello: sign is the host's signing key, x25519
// its device key.
func NewHostHello(sign ed25519.PrivateKey, x25519 [32]byte, room RoomID) ([]byte, error) {
	sig, err := Bind(sign, x25519)
	if err != nil {
		return nil, err
	}
	if room == (RoomID{}) {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, hostHelloLen)
	b = append(b, MsgHostHello)
	b = append(b, sign.Public().(ed25519.PublicKey)...)
	b = append(b, sig...)
	return append(b, room[:]...), nil
}

// DecodeHostHello parses a hello received on the channel of the device key
// hostX25519 and verifies the binding of the signing key it carries to that
// device key.
func DecodeHostHello(b []byte, hostX25519 [32]byte) (PublicIdentity, RoomID, error) {
	var room RoomID
	if len(b) != hostHelloLen || b[0] != MsgHostHello {
		return PublicIdentity{}, room, ErrMalformed
	}
	id := PublicIdentity{X25519: hostX25519, Ed25519: bytes.Clone(b[1:33])}
	if !VerifyBinding(id, b[33:33+BindingLen]) {
		return PublicIdentity{}, room, ErrMalformed
	}
	copy(room[:], b[33+BindingLen:])
	if room == (RoomID{}) {
		return PublicIdentity{}, room, ErrMalformed
	}
	return id, room, nil
}

// MarshalHelloRequest asks the host for a HostHello: type(1)=9.
func MarshalHelloRequest() []byte { return []byte{MsgHelloRequest} }

// DecodeHelloRequest checks a HelloRequest.
func DecodeHelloRequest(b []byte) error {
	if len(b) != 1 || b[0] != MsgHelloRequest {
		return ErrMalformed
	}
	return nil
}

// Document messages (owner-away mode, docs/02 2.15). The signed documents are
// self-verifying: a member takes one only after checking the owner's signature,
// whoever sent it and over whatever channel, so these messages carry no
// authority of their own. A member that holds a newer document than its peer
// says it has sends it on.
const (
	MsgDocHave     byte = 10 // member <-> member: the newest document versions held
	MsgDocRegistry byte = 11 // a signed registry
	MsgDocRules    byte = 12 // signed rules
	MsgGuestPass   byte = 13 // a signed guest pass (the guest's own, or to the guest from the owner)
	MsgPassEnd     byte = 14 // guest -> member: "my pass ends, I am leaving"
)

// MarshalDocHave encodes the versions held: type(1)=10 | registry(4 BE) | rules(4 BE).
func MarshalDocHave(registry, rules uint32) []byte {
	b := []byte{MsgDocHave}
	b = binary.BigEndian.AppendUint32(b, registry)
	return binary.BigEndian.AppendUint32(b, rules)
}

// DecodeDocHave parses a DocHave.
func DecodeDocHave(b []byte) (registry, rules uint32, err error) {
	if len(b) != 9 || b[0] != MsgDocHave {
		return 0, 0, ErrMalformed
	}
	return binary.BigEndian.Uint32(b[1:5]), binary.BigEndian.Uint32(b[5:9]), nil
}

// MarshalDocRegistry wraps a signed registry.
func MarshalDocRegistry(signed []byte) ([]byte, error) {
	if _, _, _, err := parseSignedRegistryStructure(signed); err != nil {
		return nil, err
	}
	return append([]byte{MsgDocRegistry}, signed...), nil
}

// DecodeDocRegistry returns the signed registry in a DocRegistry after a
// structural check; the signature is checked by RegistryTracker.Accept.
func DecodeDocRegistry(b []byte) ([]byte, error) {
	if len(b) < 1 || b[0] != MsgDocRegistry {
		return nil, ErrMalformed
	}
	if _, _, _, err := parseSignedRegistryStructure(b[1:]); err != nil {
		return nil, err
	}
	return bytes.Clone(b[1:]), nil
}

// MarshalDocRules wraps signed rules.
func MarshalDocRules(signed []byte) ([]byte, error) {
	if _, _, _, err := parseSignedRulesStructure(signed); err != nil {
		return nil, err
	}
	return append([]byte{MsgDocRules}, signed...), nil
}

// DecodeDocRules returns the signed rules in a DocRules after a structural check.
func DecodeDocRules(b []byte) ([]byte, error) {
	if len(b) < 1 || b[0] != MsgDocRules {
		return nil, ErrMalformed
	}
	if _, _, _, err := parseSignedRulesStructure(b[1:]); err != nil {
		return nil, err
	}
	return bytes.Clone(b[1:]), nil
}

// MarshalGuestPass wraps a signed guest pass.
func MarshalGuestPass(signed []byte) ([]byte, error) {
	if _, _, _, err := parseGuestPassStructure(signed); err != nil {
		return nil, err
	}
	return append([]byte{MsgGuestPass}, signed...), nil
}

// DecodeGuestPass returns the signed pass in a GuestPass after a structural check.
func DecodeGuestPass(b []byte) ([]byte, error) {
	if len(b) < 1 || b[0] != MsgGuestPass {
		return nil, ErrMalformed
	}
	if _, _, _, err := parseGuestPassStructure(b[1:]); err != nil {
		return nil, err
	}
	return bytes.Clone(b[1:]), nil
}

// MarshalPassEnd encodes type(1)=14 | pass ID(8).
func MarshalPassEnd(id PassID) []byte { return append([]byte{MsgPassEnd}, id[:]...) }

// DecodePassEnd parses a PassEnd.
func DecodePassEnd(b []byte) (PassID, error) {
	var id PassID
	if len(b) != 9 || b[0] != MsgPassEnd {
		return id, ErrMalformed
	}
	copy(id[:], b[1:])
	return id, nil
}

// PeekRegistryVersion returns the version in a signed registry without parsing
// or verifying it (a cheap check to skip a document that is not newer); ok is
// false for anything too short.
func PeekRegistryVersion(b []byte) (uint32, bool) {
	if len(b) < registryMinSignedSz || b[0] != registryFormat {
		return 0, false
	}
	return binary.BigEndian.Uint32(b[9:13]), true
}

// PeekRulesVersion is PeekRegistryVersion for signed rules.
func PeekRulesVersion(b []byte) (uint32, bool) {
	if len(b) != SignedRulesLen || b[0] != rulesFormat {
		return 0, false
	}
	return binary.BigEndian.Uint32(b[9:13]), true
}
