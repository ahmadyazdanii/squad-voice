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

// The name of a room (docs/14, 14.14): a fourth owner-signed document, with the
// conventions of the registry and the rules. It travels only over the pairwise
// channels of the people who are admitted; no forwarder ever gets it.

// LabelRoomName is the domain label of the signed room name.
const LabelRoomName = "squadvoice e2e v2 room name"

// Pairwise message types of the room name. A client that does not know them
// ignores them.
const (
	MsgDocName  byte = 15 // member <-> member: a signed room name
	MsgNameHave byte = 16 // the answer: the version of the name that arrived
)

const (
	roomNameFormat    = 1
	roomNameHeaderLen = 1 + 8 + 4 + 32 + 32 + 1
	// MaxSignedRoomName is the largest signed room name.
	MaxSignedRoomName = roomNameHeaderLen + MaxNameBytes + ed25519.SignatureSize
)

// RoomName is the owner-signed name of a room.
type RoomName struct {
	Room    RoomID
	Version uint32
	Owner   PublicIdentity
	Name    string // not empty, at most MaxNameBytes, as proto.SanitizeText leaves it
}

// validRoomName reports whether a name may be signed and shown as it is.
func validRoomName(s string) bool {
	return s != "" && len(s) <= MaxNameBytes && utf8.ValidString(s) && proto.SanitizeText(s, MaxNameBytes) == s
}

func (n *RoomName) marshalBody() ([]byte, error) {
	if !n.Owner.wellFormed() || !validRoomName(n.Name) {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, MaxSignedRoomName)
	b = append(b, roomNameFormat)
	b = append(b, n.Room[:]...)
	b = binary.BigEndian.AppendUint32(b, n.Version)
	b = append(b, n.Owner.X25519[:]...)
	b = append(b, n.Owner.Ed25519...)
	b = append(b, byte(len(n.Name)))
	return append(b, n.Name...), nil
}

// Sign returns body || Ed25519(LabelRoomName || body):
//
//	format(1)=1 | room(8) | version(4 BE) | owner X25519(32) | owner Ed25519(32) |
//	nameLen(1) | name | signature(64)
func (n *RoomName) Sign(priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize || !bytes.Equal(priv.Public().(ed25519.PublicKey), n.Owner.Ed25519) {
		return nil, errors.New("e2e: signing key is not the room owner key")
	}
	body, err := n.marshalBody()
	if err != nil {
		return nil, err
	}
	return append(body, ed25519.Sign(priv, signedInput(LabelRoomName, body))...), nil
}

func parseSignedRoomNameStructure(b []byte) (n *RoomName, body, sig []byte, err error) {
	if len(b) < roomNameHeaderLen+ed25519.SignatureSize || len(b) > MaxSignedRoomName || b[0] != roomNameFormat {
		return nil, nil, nil, ErrMalformed
	}
	body, sig = b[:len(b)-ed25519.SignatureSize], b[len(b)-ed25519.SignatureSize:]
	if len(body) != roomNameHeaderLen+int(body[77]) {
		return nil, nil, nil, ErrMalformed
	}
	n = &RoomName{Version: binary.BigEndian.Uint32(body[9:13]), Name: string(body[roomNameHeaderLen:])}
	copy(n.Room[:], body[1:9])
	copy(n.Owner.X25519[:], body[13:45])
	n.Owner.Ed25519 = bytes.Clone(body[45:77])
	if re, err := n.marshalBody(); err != nil || !bytes.Equal(re, body) {
		return nil, nil, nil, ErrMalformed
	}
	return n, body, sig, nil
}

// ParseSignedRoomName decodes a signed room name and verifies it under the
// pinned owner. The caller checks the room.
func ParseSignedRoomName(b []byte, owner PublicIdentity) (*RoomName, error) {
	n, body, sig, err := parseSignedRoomNameStructure(b)
	if err != nil {
		return nil, err
	}
	if !owner.wellFormed() || !n.Owner.Equal(owner) {
		return nil, ErrWrongOwner
	}
	if !ed25519.Verify(owner.Ed25519, signedInput(LabelRoomName, body), sig) {
		return nil, ErrBadSignature
	}
	return n, nil
}

// PeekRoomNameVersion reads the version of a signed room name without verifying
// it (to decide what is worth verifying).
func PeekRoomNameVersion(b []byte) (uint32, bool) {
	if len(b) < 13 || b[0] != roomNameFormat {
		return 0, false
	}
	return binary.BigEndian.Uint32(b[9:13]), true
}

// RoomNameTracker accepts the name of one room from one pinned owner, never
// going back to a lower or equal version. Version 0 is never accepted.
type RoomNameTracker struct {
	mu      sync.Mutex
	room    RoomID
	owner   PublicIdentity
	version uint32
	last    *RoomName
}

// NewRoomNameTracker pins the room and the owner identity.
func NewRoomNameTracker(room RoomID, owner PublicIdentity) *RoomNameTracker {
	owner.Ed25519 = bytes.Clone(owner.Ed25519)
	return &RoomNameTracker{room: room, owner: owner}
}

// Accept verifies a signed room name and records it if valid, for this room and
// strictly newer than the last accepted version.
func (t *RoomNameTracker) Accept(b []byte) (*RoomName, error) {
	n, err := ParseSignedRoomName(b, t.owner)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n.Room != t.room {
		return nil, ErrWrongRoom
	}
	if n.Version == 0 || n.Version <= t.version {
		return nil, ErrVersionStale
	}
	t.version, t.last = n.Version, n
	return n, nil
}

// Version returns the newest accepted version (0 if none).
func (t *RoomNameTracker) Version() uint32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.version
}

// Current returns the newest accepted name, or nil.
func (t *RoomNameTracker) Current() *RoomName {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

// MarshalDocName wraps a signed room name: type(1)=15 | the signed name.
func MarshalDocName(signed []byte) ([]byte, error) {
	if _, _, _, err := parseSignedRoomNameStructure(signed); err != nil {
		return nil, err
	}
	return append([]byte{MsgDocName}, signed...), nil
}

// DecodeDocName returns the signed room name of a DocName, structurally valid
// and not yet verified.
func DecodeDocName(b []byte) ([]byte, error) {
	if len(b) < 2 || b[0] != MsgDocName {
		return nil, ErrMalformed
	}
	if _, _, _, err := parseSignedRoomNameStructure(b[1:]); err != nil {
		return nil, err
	}
	return bytes.Clone(b[1:]), nil
}

// MarshalNameHave encodes type(1)=16 | version(4 BE).
func MarshalNameHave(version uint32) []byte {
	return binary.BigEndian.AppendUint32([]byte{MsgNameHave}, version)
}

// DecodeNameHave parses a NameHave.
func DecodeNameHave(b []byte) (uint32, error) {
	if len(b) != 5 || b[0] != MsgNameHave {
		return 0, ErrMalformed
	}
	return binary.BigEndian.Uint32(b[1:]), nil
}
