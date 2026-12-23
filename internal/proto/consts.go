// Package proto implements the SquadVoice wire protocol: message formats,
// the Noise IKpsk2 handshake, and the encrypted transport.
package proto

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// Datagram types (first byte).
const (
	TypeInit     = 0x01
	TypeResponse = 0x02
	// TypeUpdateRequired is the whole answer a v2 host gives to an Init of
	// another protocol version whose mac1 is valid: type, the host's version,
	// and the first 8 bytes of the Init's ephemeral key (so only the sender of
	// that Init can recognise it). It is smaller than the Init, so it cannot
	// amplify traffic.
	TypeUpdateRequired = 0x03
	// TypeCookieReply is the answer to an Init whose mac1 is valid when the host
	// is busy with strangers (docs/02 2.5.3): it carries a cookie that the
	// sender of that Init puts into mac2 of the Init it sends again. It is smaller
	// than an Init, so it cannot amplify traffic.
	TypeCookieReply = 0x04
	TypeData        = 0x10
)

// Payload types (first byte of a decrypted Data payload).
const (
	MsgVoiceC2S = 0x01
	MsgVoiceS2C = 0x02
	MsgPing     = 0x03
	MsgPong     = 0x04
	MsgRoster   = 0x05
	MsgBye      = 0x06
	MsgStatus   = 0x07
	// MsgLinkStats is optional (added after v1.0.0): older clients ignore
	// payload types they do not know.
	MsgLinkStats = 0x08

	// Screen sharing (added after v1.1.0; older peers ignore these types).
	MsgCaps           = 0x09 // server -> client: what the server allows
	MsgShareState     = 0x0A // client -> server: announce / refresh a share
	MsgWatch          = 0x0B // client -> server: subscribe to a share
	MsgVideoC2S       = 0x0C // client -> server: one video fragment
	MsgVideoS2C       = 0x0D // server -> client: one video fragment
	MsgViewerFeedback = 0x0E // client -> server: viewer loss, NACKs, key requests
	MsgSharerFeedback = 0x0F // server -> client: sharer keyframe request, NACKs, budget

	// Screen share sound (added after v1.2.0; older peers ignore these types).
	MsgShareAudioC2S = 0x10 // client -> server: one Opus frame of the share sound
	MsgShareAudioS2C = 0x11 // server -> client: the same, with the sharer user ID

	// Music player (added after v1.2.0 with share sound; older peers ignore these).
	MsgMusicState    = 0x12 // client -> server: announce / refresh the music stream
	MsgMusicInfo     = 0x13 // server -> client: who plays what app, to everyone
	MsgMusicMeta     = 0x14 // client -> server: track title, artist or an art chunk
	MsgMusicMetaS2C  = 0x15 // server -> client: the same, relayed
	MsgMusicAudioC2S = 0x16 // client -> server: one Opus frame of music
	MsgMusicAudioS2C = 0x17 // server -> client: the same, with the player user ID
	MsgMusicNack     = 0x18 // both ways: sequence numbers of music frames to send again

	// Host restart for an update (added after v1.3.0; older clients ignore it).
	MsgHostRestarting = 0x19 // server -> client: the host restarts and the room comes back

	// Pairwise channels between members (protocol v2). The forwarder only
	// routes them and never parses the opaque part.
	MsgPairC2S = 0x1A // client -> server: opaque message for another member
	MsgPairS2C = 0x1B // server -> client: the same, with the sender's user ID
)

// Handshake modes in the Init payload.
const (
	ModeMember = 0
	ModeInvite = 1
	// ModeClaim is used only towards a private relay (docs/12): the first
	// connection of a new owner, keyed by the claim code. The payload then
	// carries a claim proof (InitPayload.Claim); a forwarder that is not a
	// relay drops it.
	ModeClaim = 2
	// ModeManage is used only towards a private relay, with the key of its first
	// room, by its owner: a session that creates, deletes and lists rooms and is
	// no member of any (docs/14, 14.5). Everyone else gets no answer to it.
	ModeManage = 3
)

// Status values.
const (
	StatusWaiting  = 0
	StatusAdmitted = 1
	StatusDenied   = 2
	StatusFull     = 3
	StatusLocked   = 4
)

// Bye reasons.
const (
	ByeLeave      = 0
	ByeKicked     = 1
	ByeHostClosed = 2
	ByeDenied     = 3
	// ByeRestart is a leave for an update restart: the user comes back within
	// the reconnect window, so an "allow once" admission is kept (ByeLeave
	// ends it).
	ByeRestart = 4
	// ByeRelayStopped is what a private relay says to everyone when its program
	// stops (an upgrade, a restart of the service): the members of a relay room
	// treat it as a lost connection and reconnect by themselves.
	ByeRelayStopped = 5
)

// Roster entry flags.
const (
	FlagMuted       = 1 << 0
	FlagDeafened    = 1 << 1
	FlagServerMuted = 1 << 2
	FlagHost        = 1 << 3
	FlagSharing     = 1 << 4 // the user is sharing their screen
	FlagSharePaused = 1 << 5 // the share is paused
	FlagWatching    = 1 << 6 // the user watches at least one share
	FlagShareAudio  = 1 << 7 // the user share carries sound
)

// Size limits.
const (
	MaxDatagram   = 1200
	DataHeaderLen = 9
	TagLen        = 16
	MaxPlaintext  = MaxDatagram - DataHeaderLen - TagLen // 1175
	MaxOpus       = 400
	// An Init is the Noise message (ending at InitNoiseEnd), mac1 (ending at
	// InitBodyLen) and mac2 (ending at InitLen). mac1 covers the first part, mac2
	// everything before it.
	InitNoiseEnd = 148
	InitBodyLen  = 164
	InitLen      = 180
	// CookieLen is the size of a cookie and of mac1 and mac2.
	CookieLen = 16
	// CookieReplyLen is the size of the cookie reply: type, version, the mac1 of the
	// Init it answers, the cookie.
	CookieReplyLen = 2 + 16 + CookieLen
	ResponseLen    = 62
	InitPayloadLen = 50
	// Version is the protocol version: the second byte of every Init and the
	// Noise prologue. Version 2 is the end-to-end encrypted protocol.
	Version = 2
	// SealedOverhead is what sealing adds to a content payload on the wire: key
	// ID 1, counter 6, AEAD tag 16 and the sender's Ed25519 signature 64. It
	// equals e2e.SignedOverhead; the client tests check that.
	SealedOverhead = 87
	// MaxPairOpaque is the largest opaque pairwise message in one datagram.
	MaxPairOpaque = MaxPlaintext - 2
	// UpdateRequiredLen is the size of the update-required datagram.
	UpdateRequiredLen = 10
)

// ErrMalformed is returned by parsers for input that is too short or
// otherwise invalid.
var ErrMalformed = errors.New("proto: malformed message")

// Keypair is an X25519 key pair.
type Keypair struct {
	Private [32]byte
	Public  [32]byte
}

// GenerateKeypair creates a fresh random X25519 key pair.
func GenerateKeypair() (Keypair, error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return Keypair{}, err
	}
	var kp Keypair
	copy(kp.Private[:], k.Bytes())
	copy(kp.Public[:], k.PublicKey().Bytes())
	return kp, nil
}

// KeypairFromPrivate derives the public half of a private key.
func KeypairFromPrivate(priv [32]byte) (Keypair, error) {
	k, err := ecdh.X25519().NewPrivateKey(priv[:])
	if err != nil {
		return Keypair{}, err
	}
	kp := Keypair{Private: priv}
	copy(kp.Public[:], k.PublicKey().Bytes())
	return kp, nil
}

// Fingerprint returns a short, human-comparable identifier of a public key
// (four groups of four Crockford characters).
func Fingerprint(pub [32]byte) string {
	h := sha256.New()
	h.Write([]byte("squadvoice fingerprint"))
	h.Write(pub[:])
	s := EncodeBase32(h.Sum(nil)[:10])
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}
