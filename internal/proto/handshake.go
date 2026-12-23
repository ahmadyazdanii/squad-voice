package proto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/flynn/noise"
)

var noiseSuite = noise.NewCipherSuite(noise.DH25519, noise.CipherAESGCM, noise.HashSHA256)

var prologue = []byte("squadvoice/2")

// Both sides construct the handshake with PresharedKeyPlacement 2 so that the
// protocol name ("...IKpsk2...") and the e-token PSK mixing are identical even
// though the responder only learns the PSK after reading message 1.
func noiseConfig(initiator bool, static Keypair, peer []byte, psk []byte) noise.Config {
	return noise.Config{
		CipherSuite:           noiseSuite,
		Pattern:               noise.HandshakeIK,
		Initiator:             initiator,
		Prologue:              prologue,
		PresharedKey:          psk,
		PresharedKeyPlacement: 2,
		StaticKeypair:         noise.DHKey{Private: static.Private[:], Public: static.Public[:]},
		PeerStatic:            peer,
	}
}

// MAC1Key derives the key that authenticates Init datagrams to a given host.
func MAC1Key(hostPub [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("squadvoice mac1"))
	h.Write(hostPub[:])
	var k [32]byte
	h.Sum(k[:0])
	return k
}

func computeMAC1(key *[32]byte, data []byte) [16]byte {
	m := hmac.New(sha256.New, key[:])
	m.Write(data)
	var sum [32]byte
	m.Sum(sum[:0])
	var out [16]byte
	copy(out[:], sum[:16])
	return out
}

// CheckInitMAC1 reports whether d has the shape of an Init and a valid mac1.
// It performs no public-key operation and is safe to call on any datagram.
func CheckInitMAC1(key *[32]byte, d []byte) bool {
	if len(d) != InitLen || d[0] != TypeInit || d[1] != Version {
		return false
	}
	want := computeMAC1(key, d[:InitNoiseEnd])
	return hmac.Equal(want[:], d[InitNoiseEnd:InitBodyLen])
}

// CheckOtherVersionInit reports whether d is an Init of another protocol version
// (an older or newer app) with a valid mac1. The mac1 construction is the same
// in every version, so a host can tell such an app that it must update without
// doing any public-key work. It is safe to call on any datagram.
func CheckOtherVersionInit(key *[32]byte, d []byte) bool {
	// Version 1 had no mac2 (164 bytes); a later version may have one.
	if (len(d) != InitLen && len(d) != InitBodyLen) || d[0] != TypeInit || d[1] == Version {
		return false
	}
	want := computeMAC1(key, d[:InitNoiseEnd])
	return hmac.Equal(want[:], d[InitNoiseEnd:InitBodyLen])
}

// AppendUpdateRequired appends the update-required answer to an Init d that
// passed CheckOtherVersionInit: type, this host's version, and the first 8 bytes
// of the Init's ephemeral key (offset 2 in every version).
func AppendUpdateRequired(dst, d []byte) []byte {
	dst = append(dst, TypeUpdateRequired, Version)
	return append(dst, d[2:10]...)
}

// ParseUpdateRequired returns the host's protocol version if d is an
// update-required answer.
func ParseUpdateRequired(d []byte) (hostVersion uint8, err error) {
	if len(d) != UpdateRequiredLen || d[0] != TypeUpdateRequired {
		return 0, ErrMalformed
	}
	return d[1], nil
}

// InitPayload is the encrypted payload of an Init. Bytes 18 to 49 of the
// marshalled form were the user name in protocol v1; in v2 the forwarder never
// learns names, so they are reserved and must be zero. Only in ModeClaim (a private
// relay, docs/12) bytes 17 to 49 hold the claim proof and the invite ID is zero.
type InitPayload struct {
	TimestampMs uint64
	Mode        uint8
	InviteID    [8]byte
	Claim       [32]byte
}

func (p *InitPayload) marshal() ([]byte, error) {
	if p.Mode > ModeManage {
		return nil, ErrMalformed
	}
	if p.Mode == ModeManage && p.InviteID != ([8]byte{}) {
		return nil, ErrMalformed
	}
	if (p.Mode == ModeClaim && p.InviteID != ([8]byte{})) || (p.Mode != ModeClaim && p.Claim != ([32]byte{})) {
		return nil, ErrMalformed
	}
	b := make([]byte, InitPayloadLen)
	binary.BigEndian.PutUint64(b, p.TimestampMs)
	b[8] = p.Mode
	copy(b[9:17], p.InviteID[:])
	copy(b[17:49], p.Claim[:])
	return b, nil
}

func parseInitPayload(b []byte) (InitPayload, error) {
	var p InitPayload
	if len(b) != InitPayloadLen {
		return p, ErrMalformed
	}
	p.TimestampMs = binary.BigEndian.Uint64(b)
	p.Mode = b[8]
	if p.Mode > ModeManage {
		return p, ErrMalformed
	}
	copy(p.InviteID[:], b[9:17])
	if p.Mode == ModeClaim {
		if p.InviteID != ([8]byte{}) {
			return p, ErrMalformed
		}
		if b[49] != 0 {
			return p, ErrMalformed
		}
		copy(p.Claim[:], b[17:49])
		return p, nil
	}
	if p.Mode == ModeManage && p.InviteID != ([8]byte{}) {
		return p, ErrMalformed
	}
	for _, v := range b[17:] {
		if v != 0 {
			return p, ErrMalformed // reserved: the name of protocol v1
		}
	}
	return p, nil
}

// Initiator is the client side of the handshake.
type Initiator struct {
	hs        *noise.HandshakeState
	datagram  []byte // mac2 is zero
	mac1      [CookieLen]byte
	mac1Key   [32]byte
	ephPrefix [8]byte
	done      bool
}

// NewInitiator builds the Init datagram. psk is the invite secret in invite
// mode and 32 zero bytes in member mode. The datagram is fixed; retransmit
// the same bytes.
func NewInitiator(static Keypair, hostPub [32]byte, psk [32]byte, p InitPayload) (*Initiator, error) {
	hs, err := noise.NewHandshakeState(noiseConfig(true, static, hostPub[:], psk[:]))
	if err != nil {
		return nil, err
	}
	pl, err := p.marshal()
	if err != nil {
		return nil, err
	}
	d := make([]byte, 2, InitLen)
	d[0], d[1] = TypeInit, Version
	d, _, _, err = hs.WriteMessage(d, pl)
	if err != nil {
		return nil, err
	}
	if len(d) != InitNoiseEnd {
		return nil, fmt.Errorf("proto: unexpected init size %d", len(d))
	}
	k := MAC1Key(hostPub)
	mac := computeMAC1(&k, d)
	d = append(d, mac[:]...)
	d = append(d, make([]byte, CookieLen)...) // mac2: no cookie yet
	in := &Initiator{hs: hs, datagram: d, mac1Key: k}
	copy(in.mac1[:], mac[:])
	copy(in.ephPrefix[:], d[2:10])
	return in, nil
}

// IsUpdateRequired reports whether d is the update-required answer to this
// Initiator's Init: the host speaks another protocol version.
func (in *Initiator) IsUpdateRequired(d []byte) bool {
	if _, err := ParseUpdateRequired(d); err != nil {
		return false
	}
	return hmac.Equal(d[2:10], in.ephPrefix[:])
}

// VersionProbe returns this Init marked as one of a protocol version that never
// existed, with a valid mac1. A host that holds the key answers it "update
// required" (see CheckOtherVersionInit) whatever it thinks of the sender, which
// tells an initiator that got no answer whether anyone is there at all.
func (in *Initiator) VersionProbe() []byte {
	d := append([]byte(nil), in.datagram...)
	d[1] = probeVersion
	mac := computeMAC1(&in.mac1Key, d[:InitNoiseEnd])
	copy(d[InitNoiseEnd:InitBodyLen], mac[:])
	return d
}

const probeVersion = 0

// Datagram returns the Init bytes to send (and to retransmit unchanged).
func (in *Initiator) Datagram() []byte { return in.datagram }

// Finish processes a Response. It returns an authenticated Session and the
// user ID the server assigned. A failed attempt leaves the Initiator usable
// for a later genuine Response. Finish must not be called concurrently.
func (in *Initiator) Finish(resp []byte) (*Session, uint8, error) {
	if in.done {
		return nil, 0, ErrAuth
	}
	if len(resp) != ResponseLen || resp[0] != TypeResponse ||
		!hmac.Equal(resp[1:9], in.ephPrefix[:]) {
		return nil, 0, ErrMalformed
	}
	pl, cs1, cs2, err := in.hs.ReadMessage(nil, resp[9:])
	if err != nil || cs1 == nil || len(pl) != 5 {
		return nil, 0, ErrAuth
	}
	in.done = true
	sid := binary.BigEndian.Uint32(pl)
	s, err := newSession(sid, cs1.UnsafeKey(), cs2.UnsafeKey())
	if err != nil {
		return nil, 0, err
	}
	return s, pl[4], nil
}

// Responder is the server side of the handshake. It is created from message
// 1 so that the server can pick the PSK from the mode and invite ID.
type Responder struct {
	hs           *noise.HandshakeState
	ephPrefix    [8]byte
	ClientStatic [32]byte
	Payload      InitPayload
}

// ErrBadInit is returned when an Init does not decrypt or parse.
var ErrBadInit = errors.New("proto: bad init")

// NewResponder reads Init message 1. The caller must have verified mac1.
// This performs X25519 operations.
func NewResponder(host Keypair, d []byte) (*Responder, error) {
	if len(d) != InitLen || d[0] != TypeInit || d[1] != Version {
		return nil, ErrBadInit
	}
	hs, err := noise.NewHandshakeState(noiseConfig(false, host, nil, nil))
	if err != nil {
		return nil, err
	}
	pl, _, _, err := hs.ReadMessage(nil, d[2:InitNoiseEnd])
	if err != nil {
		return nil, ErrBadInit
	}
	r := &Responder{hs: hs}
	if r.Payload, err = parseInitPayload(pl); err != nil {
		return nil, ErrBadInit
	}
	if len(hs.PeerStatic()) != 32 {
		return nil, ErrBadInit
	}
	copy(r.ClientStatic[:], hs.PeerStatic())
	copy(r.ephPrefix[:], d[2:10])
	return r, nil
}

// Respond sets the PSK and produces Message 2 plus the transport session.
// It must be called at most once.
func (r *Responder) Respond(psk [32]byte, sessionID uint32, userID uint8) ([]byte, *Session, error) {
	if err := r.hs.SetPresharedKey(psk[:]); err != nil {
		return nil, nil, err
	}
	var pl [5]byte
	binary.BigEndian.PutUint32(pl[:], sessionID)
	pl[4] = userID
	out := make([]byte, 9, ResponseLen)
	out[0] = TypeResponse
	copy(out[1:9], r.ephPrefix[:])
	out, cs1, cs2, err := r.hs.WriteMessage(out, pl[:])
	if err != nil || cs1 == nil || len(out) != ResponseLen {
		return nil, nil, errors.New("proto: respond failed")
	}
	s, err := newSession(sessionID, cs2.UnsafeKey(), cs1.UnsafeKey())
	if err != nil {
		return nil, nil, err
	}
	return out, s, nil
}
