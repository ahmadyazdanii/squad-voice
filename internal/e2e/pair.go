package e2e

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"sync"

	"github.com/flynn/noise"

	"squadvoice/internal/proto"
)

// A pairwise channel is a Noise session between two devices' X25519 keys,
// carried as opaque byte strings by the caller (a forwarder relays them later).
//
//	PairIK: Noise IK. The initiator (a joining member) knows the responder's
//	        (the host's) static key from the invite; the responder learns the
//	        initiator's static key and must check it (RemoteStatic).
//	PairKK: Noise KK. Both static keys are known beforehand, from the signed
//	        member list.
//
// Cipher suite 25519 / AESGCM / SHA256 as in protocol v1; prologue is
// "squadvoice/2 pair" followed by the 8 byte room ID, so a channel for one room
// can never complete in another. Handshake payloads are empty: everything
// private travels afterwards as transport messages, which are forward secret.
// After the handshake the two Noise transport keys are used directly with
// AES-256-GCM and an explicit 64-bit counter on the wire (messages may be
// reordered or lost by the forwarder), protected by a replay window.

// PairKind selects the Noise pattern.
type PairKind uint8

// Pairwise channel kinds.
const (
	PairIK PairKind = 1
	PairKK PairKind = 2
)

// Pairwise size bounds.
const (
	// MaxPairPlain bounds one pairwise plaintext (a signed registry is the
	// largest message, MaxSignedRegistry+1, about 6.5 KB; a roster is 3 KB).
	MaxPairPlain = 8192
	// pairCounterLen is the explicit counter in front of each transport message.
	pairCounterLen = 8
	gcmTagLen      = 16
	// maxCounter is the highest counter used or accepted (2^48 - 1).
	maxCounter = 1<<48 - 1

	ikMsg1Len = 96 // e(32) s(32+16) payload tag(16)
	kkMsg1Len = 48 // e(32) payload tag(16)
	msg2Len   = 48 // e(32) payload tag(16), both patterns
)

// ErrHandshake is returned for every handshake failure. A channel that failed
// is dead; make a new one.
var ErrHandshake = errors.New("e2e: pairwise handshake failed")

var pairSuite = noise.NewCipherSuite(noise.DH25519, noise.CipherAESGCM, noise.HashSHA256)

type pairState uint8

const (
	pairStart   pairState = iota // nothing done
	pairWaiting                  // initiator sent message 1, waits for message 2
	pairDone                     // transport keys established
	pairFailed                   // dead
)

// PairChannel is one end of a pairwise channel. It is safe for concurrent use.
type PairChannel struct {
	mu        sync.Mutex
	kind      PairKind
	initiator bool
	hs        *noise.HandshakeState
	state     pairState

	remote    [32]byte // peer static key, valid once known
	remoteSet bool

	send, recv cipher.AEAD
	sendCtr    uint64
	win        replayWindow
}

func newPair(kind PairKind, initiator bool, room RoomID, local proto.Keypair, remote *[32]byte) (*PairChannel, error) {
	cfg := noise.Config{
		CipherSuite: pairSuite,
		Initiator:   initiator,
		Prologue:    append([]byte(LabelPairPrologue), room[:]...),
		StaticKeypair: noise.DHKey{
			Private: local.Private[:],
			Public:  local.Public[:],
		},
	}
	c := &PairChannel{kind: kind, initiator: initiator}
	switch kind {
	case PairIK:
		cfg.Pattern = noise.HandshakeIK
		if initiator {
			if remote == nil {
				return nil, errors.New("e2e: IK initiator needs the responder key")
			}
			cfg.PeerStatic = remote[:]
		} else if remote != nil {
			return nil, errors.New("e2e: IK responder learns the initiator key")
		}
	case PairKK:
		cfg.Pattern = noise.HandshakeKK
		if remote == nil {
			return nil, errors.New("e2e: KK needs the peer key")
		}
		cfg.PeerStatic = remote[:]
	default:
		return nil, errors.New("e2e: unknown pair kind")
	}
	if remote != nil {
		c.remote, c.remoteSet = *remote, true
	}
	hs, err := noise.NewHandshakeState(cfg)
	if err != nil {
		return nil, err
	}
	c.hs = hs
	return c, nil
}

// NewPairInitiator starts a channel as the initiator. remote is the peer's
// X25519 key. Call Handshake(nil) to get the first message.
func NewPairInitiator(kind PairKind, room RoomID, local proto.Keypair, remote [32]byte) (*PairChannel, error) {
	return newPair(kind, true, room, local, &remote)
}

// NewPairResponder starts a channel as the responder. For PairIK remote must be
// nil (the initiator's key is learned); for PairKK it is the peer's known key.
func NewPairResponder(kind PairKind, room RoomID, local proto.Keypair, remote *[32]byte) (*PairChannel, error) {
	return newPair(kind, false, room, local, remote)
}

func (c *PairChannel) fail() ([]byte, bool, error) {
	c.state = pairFailed
	c.hs = nil
	return nil, false, ErrHandshake
}

// Handshake advances the handshake.
//
// The initiator calls Handshake(nil) once, sends the returned message, and
// calls Handshake(reply) with the responder's answer (done is then true). The
// responder calls Handshake(first) with the initiator's message and sends the
// returned reply (done is then true).
//
// Any malformed or unauthenticated input kills the channel: it returns
// ErrHandshake and every later call fails too.
func (c *PairChannel) Handshake(msg []byte) (reply []byte, done bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.state == pairStart && c.initiator:
		if len(msg) != 0 {
			return c.fail()
		}
		out, _, _, err := c.hs.WriteMessage(nil, nil)
		if err != nil {
			return c.fail()
		}
		c.state = pairWaiting
		return out, false, nil

	case c.state == pairWaiting && c.initiator:
		if len(msg) != msg2Len {
			return c.fail()
		}
		pl, cs1, cs2, err := c.hs.ReadMessage(nil, msg)
		if err != nil || len(pl) != 0 || cs1 == nil || cs2 == nil {
			return c.fail()
		}
		c.finish(cs1, cs2) // initiator sends with cs1, receives with cs2
		return nil, true, nil

	case c.state == pairStart && !c.initiator:
		want := kkMsg1Len
		if c.kind == PairIK {
			want = ikMsg1Len
		}
		if len(msg) != want {
			return c.fail()
		}
		pl, _, _, err := c.hs.ReadMessage(nil, msg)
		if err != nil || len(pl) != 0 {
			return c.fail()
		}
		if c.kind == PairIK {
			ps := c.hs.PeerStatic()
			if len(ps) != 32 {
				return c.fail()
			}
			copy(c.remote[:], ps)
			c.remoteSet = true
		}
		out, cs1, cs2, err := c.hs.WriteMessage(nil, nil)
		if err != nil || cs1 == nil || cs2 == nil || len(out) != msg2Len {
			return c.fail()
		}
		c.finish(cs2, cs1) // responder sends with cs2, receives with cs1
		return out, true, nil
	}
	return c.fail()
}

// finish installs the transport keys. The Noise cipher states are only used to
// get the two keys; counters and replay protection are ours.
func (c *PairChannel) finish(send, recv *noise.CipherState) {
	sk, rk := send.UnsafeKey(), recv.UnsafeKey()
	c.send, c.recv = mustGCM(sk), mustGCM(rk)
	clear(sk[:])
	clear(rk[:])
	c.hs = nil
	c.state = pairDone
}

// mustGCM builds AES-256-GCM from a 32 byte key; it cannot fail for that size.
func mustGCM(key [32]byte) cipher.AEAD {
	blk, err := aes.NewCipher(key[:])
	if err != nil {
		panic("e2e: aes: " + err.Error())
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		panic("e2e: gcm: " + err.Error())
	}
	return g
}

// Done reports whether the handshake finished.
func (c *PairChannel) Done() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state == pairDone
}

// RemoteStatic returns the peer's X25519 key. For an IK responder it is the
// key the initiator proved to hold; the caller must compare it with the key in
// the join request. ok is false until the key is known.
func (c *PairChannel) RemoteStatic() (key [32]byte, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.remote, c.remoteSet
}

// pairNonce is the Noise AESGCM nonce layout: 4 zero bytes, then the counter.
func pairNonce(ctr uint64) [12]byte {
	var n [12]byte
	binary.BigEndian.PutUint64(n[4:], ctr)
	return n
}

// Seal encrypts one message: counter(8, BE) || AES-GCM(plain). The counter
// starts at 1 and the channel refuses to go past 2^48-1.
func (c *PairChannel) Seal(plain []byte) ([]byte, error) {
	if len(plain) > MaxPairPlain {
		return nil, ErrTooLarge
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != pairDone {
		return nil, errors.New("e2e: pairwise channel not established")
	}
	if c.sendCtr >= maxCounter {
		return nil, ErrRekey
	}
	c.sendCtr++
	out := make([]byte, pairCounterLen, pairCounterLen+len(plain)+gcmTagLen)
	binary.BigEndian.PutUint64(out, c.sendCtr)
	n := pairNonce(c.sendCtr)
	// The counter is also authenticated as additional data.
	return c.send.Seal(out, n[:], plain, out[:pairCounterLen]), nil
}

// Open decrypts one message. Anything that is not an authentic, fresh message
// from the peer returns ErrOpen.
func (c *PairChannel) Open(msg []byte) ([]byte, error) {
	if len(msg) < pairCounterLen+gcmTagLen || len(msg) > pairCounterLen+MaxPairPlain+gcmTagLen {
		return nil, ErrOpen
	}
	ctr := binary.BigEndian.Uint64(msg)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != pairDone || ctr > maxCounter || !c.win.check(ctr) {
		return nil, ErrOpen
	}
	n := pairNonce(ctr)
	plain, err := c.recv.Open(nil, n[:], msg[pairCounterLen:], msg[:pairCounterLen])
	if err != nil || !c.win.commit(ctr) {
		return nil, ErrOpen
	}
	return plain, nil
}
