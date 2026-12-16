package e2e

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

// Class says which keys seal a stream: the sender's room key (voice, music,
// track data, member state) or the sharer's share key (video and share sound).
type Class uint8

// Stream classes.
const (
	ClassRoom  Class = 1
	ClassShare Class = 2
)

// StreamType identifies a kind of content. It is mixed into the subkey and
// the nonce, so two kinds of content never share a (key, nonce) pair.
type StreamType uint8

// Stream types. Values below 0x10 are room content, 0x10 and up are shares.
const (
	StreamVoice      StreamType = 0x01
	StreamMusic      StreamType = 0x02
	StreamTrackData  StreamType = 0x03
	StreamState      StreamType = 0x04
	StreamShareVideo StreamType = 0x11
	StreamShareAudio StreamType = 0x12
)

// Class returns the class of s; ok is false for an unknown stream type.
func (s StreamType) Class() (c Class, ok bool) {
	switch s {
	case StreamVoice, StreamMusic, StreamTrackData, StreamState:
		return ClassRoom, true
	case StreamShareVideo, StreamShareAudio:
		return ClassShare, true
	}
	return 0, false
}

// Sizes and limits for sealed content.
const (
	// SealedOverhead is what Pack adds to a plaintext: key ID (1), counter (6)
	// and the GCM tag (16).
	SealedOverhead = 1 + sealedCounterLen + gcmTagLen
	// MaxPlaintext bounds one sealed payload.
	MaxPlaintext = 1 << 16
	// MaxHeader bounds the caller's routing header (the AAD).
	MaxHeader = 1024

	sealedCounterLen = 6 // maxCounter fits in 48 bits

	// KeyGrace is how long a replaced key stays usable.
	KeyGrace = 5 * time.Second
	// maxKeysPerStream bounds current + replaced keys per (sender, class).
	maxKeysPerStream = 3
	// MaxKeyringEntries bounds the whole keyring.
	MaxKeyringEntries = 512
)

// Keyring errors.
var (
	// ErrStaleKey means a key is older than the current one for that sender.
	ErrStaleKey = errors.New("e2e: key older than the current key")
	// ErrKeyConflict means a different key arrived for an (epoch, key ID) we
	// already hold.
	ErrKeyConflict = errors.New("e2e: conflicting key for the same epoch and ID")
	// ErrKeyringFull means the keyring is at its bound.
	ErrKeyringFull = errors.New("e2e: keyring full")
	// ErrStream means an unknown stream type or one of the wrong class.
	ErrStream = errors.New("e2e: bad stream type for this key")
)

// SenderKey is a 32 byte secret with the identity under which it is announced:
// a room sender key (one per member and roster epoch) or a share key (one per
// share epoch). Subkeys for each stream type are derived from it.
type SenderKey struct {
	Class  Class
	Epoch  uint32 // roster epoch (room) or share epoch (share)
	KeyID  uint8  // distinguishes keys within one epoch; wraps at 256
	Secret [32]byte
}

// Epoch spaces. A room has two kinds of epoch (docs/02, 2.15). While the owner
// is the authority, the epoch of a key is the epoch of the owner's signed member
// list: a counter the owner stores, always below 2^31. While the owner is away
// no one hands out epochs, so each member names its own keys: the epoch has the
// top bit set and the rest is a counter that member keeps for as long as its
// program runs and never uses twice.
const (
	// AwayEpochBit is set in every epoch a member makes for itself.
	AwayEpochBit uint32 = 1 << 31
	// MaxAwayCounter is the largest counter an away epoch holds.
	MaxAwayCounter uint32 = AwayEpochBit - 1
)

// IsAwayEpoch reports whether e is an epoch a member made for itself.
func IsAwayEpoch(e uint32) bool { return e&AwayEpochBit != 0 }

// AwayEpoch returns the away epoch for counter n (1 to MaxAwayCounter).
func AwayEpoch(n uint32) uint32 { return AwayEpochBit | n }

// NewSenderKey makes a fresh random key.
func NewSenderKey(class Class, epoch uint32, keyID uint8) (SenderKey, error) {
	if class != ClassRoom && class != ClassShare {
		return SenderKey{}, ErrStream
	}
	k := SenderKey{Class: class, Epoch: epoch, KeyID: keyID}
	if _, err := rand.Read(k.Secret[:]); err != nil {
		return SenderKey{}, err
	}
	return k, nil
}

// Next makes the replacement key: the given epoch, key ID one higher (wrapping).
// Key IDs only need to differ between keys that are alive at the same time,
// and Keyring orders keys of one epoch by serial-number arithmetic, so a wrap
// is safe as long as fewer than 128 keys are made inside one epoch.
func (k SenderKey) Next(epoch uint32) (SenderKey, error) {
	return NewSenderKey(k.Class, epoch, k.KeyID+1)
}

// Wipe zeroes the secret.
func (k *SenderKey) Wipe() { clear(k.Secret[:]) }

// subkey derives the AES-256-GCM key for one stream of one sender key:
//
//	HKDF-SHA256(secret = key, salt = none,
//	            info = "squadvoice e2e v2 content" || stream(1) || epoch(4 BE) || keyID(1))
func subkey(k *SenderKey, stream StreamType) ([]byte, error) {
	info := make([]byte, 0, len(LabelContent)+6)
	info = append(info, LabelContent...)
	info = append(info, byte(stream))
	info = binary.BigEndian.AppendUint32(info, k.Epoch)
	info = append(info, k.KeyID)
	return hkdf.Key(sha256.New, k.Secret[:], nil, string(info), 32)
}

func streamAEAD(k *SenderKey, stream StreamType) (cipher.AEAD, error) {
	sub, err := subkey(k, stream)
	if err != nil {
		return nil, err
	}
	defer clear(sub)
	return mustGCM([32]byte(sub)), nil
}

// contentNonce: stream type (1) || 0,0,0 || 64-bit counter (BE).
func contentNonce(stream StreamType, ctr uint64) [12]byte {
	var n [12]byte
	n[0] = byte(stream)
	binary.BigEndian.PutUint64(n[4:], ctr)
	return n
}

// Sealer seals the content of one SenderKey. It owns the packet counters: they
// start at 1, never repeat for a (key, stream) pair, and the sealer refuses to
// go past 2^48-1 so the caller must make a new key. Never build a second Sealer
// for a key that has already sealed packets: it would reuse nonces. It is safe
// for concurrent use.
type Sealer struct {
	mu   sync.Mutex
	key  SenderKey
	subs map[StreamType]*sealSub
}

type sealSub struct {
	aead cipher.AEAD
	ctr  uint64
}

// NewSealer returns a sealer for k.
func NewSealer(k SenderKey) *Sealer {
	return &Sealer{key: k, subs: make(map[StreamType]*sealSub)}
}

// Key returns the key's public identity (without the secret).
func (s *Sealer) Key() (class Class, epoch uint32, keyID uint8) {
	return s.key.Class, s.key.Epoch, s.key.KeyID
}

// Seal encrypts plaintext for stream. header is authenticated, not encrypted
// (the caller's routing header, so the forwarder cannot alter it). It returns
// the packet counter used and ciphertext||tag.
func (s *Sealer) Seal(stream StreamType, header, plaintext []byte) (ctr uint64, ct []byte, err error) {
	if c, ok := stream.Class(); !ok || c != s.key.Class {
		return 0, nil, ErrStream
	}
	if len(header) > MaxHeader || len(plaintext) > MaxPlaintext {
		return 0, nil, ErrTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subs[stream]
	if sub == nil {
		if s.key.Secret == [32]byte{} {
			return 0, nil, ErrOpen // wiped
		}
		a, err := streamAEAD(&s.key, stream)
		if err != nil {
			return 0, nil, err
		}
		sub = &sealSub{aead: a}
		s.subs[stream] = sub
	}
	if sub.ctr >= maxCounter {
		return 0, nil, ErrRekey
	}
	sub.ctr++
	n := contentNonce(stream, sub.ctr)
	return sub.ctr, sub.aead.Seal(nil, n[:], plaintext, header), nil
}

// SealPacket is Seal followed by PackSealed: keyID || counter(6) || ct.
func (s *Sealer) SealPacket(stream StreamType, header, plaintext []byte) ([]byte, error) {
	ctr, ct, err := s.Seal(stream, header, plaintext)
	if err != nil {
		return nil, err
	}
	return PackSealed(s.key.KeyID, ctr, ct)
}

// Wipe zeroes the secret and forgets the derived keys. Further Seal calls fail.
func (s *Sealer) Wipe() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key.Wipe()
	clear(s.subs)
}

// PackSealed lays out a sealed payload: keyID(1) | counter(6, BE) | ct.
func PackSealed(keyID uint8, ctr uint64, ct []byte) ([]byte, error) {
	if ctr == 0 || ctr > maxCounter || len(ct) < gcmTagLen || len(ct) > MaxPlaintext+gcmTagLen {
		return nil, ErrMalformed
	}
	b := make([]byte, 0, 1+sealedCounterLen+len(ct))
	b = append(b, keyID)
	b = append(b, byte(ctr>>40), byte(ctr>>32), byte(ctr>>24), byte(ctr>>16), byte(ctr>>8), byte(ctr))
	return append(b, ct...), nil
}

// ParseSealed splits a sealed payload. ct aliases b.
func ParseSealed(b []byte) (keyID uint8, ctr uint64, ct []byte, err error) {
	if len(b) < SealedOverhead || len(b) > 1+sealedCounterLen+MaxPlaintext+gcmTagLen {
		return 0, 0, nil, ErrMalformed
	}
	keyID = b[0]
	for _, v := range b[1 : 1+sealedCounterLen] {
		ctr = ctr<<8 | uint64(v)
	}
	if ctr == 0 {
		return 0, 0, nil, ErrMalformed
	}
	return keyID, ctr, b[1+sealedCounterLen:], nil
}

// keyRef names a key in a keyring.
type keyRef struct {
	sender uint8
	class  Class
	epoch  uint32
	id     uint8
}

type recvSub struct {
	aead cipher.AEAD
	win  replayWindow
}

type keyEntry struct {
	key     SenderKey
	retired time.Time // zero while this is the current key of its (sender, class)
	subs    map[StreamType]*recvSub
}

func (e *keyEntry) wipe() {
	e.key.Wipe()
	clear(e.subs)
	e.subs = nil
}

// newer reports whether b comes after a: by epoch, then by key ID in serial
// number arithmetic (b-a in 1..127 modulo 256), which survives the wrap.
func newer(a, b keyRef) bool {
	if b.epoch != a.epoch {
		return b.epoch > a.epoch
	}
	d := b.id - a.id
	return d >= 1 && d <= 127
}

// Keyring holds the keys a receiver has been given, per sender and class. When
// a newer key arrives for a sender, the older one stays usable for KeyGrace so
// packets in flight still open, then it is wiped. It is safe for concurrent use.
type Keyring struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[keyRef]*keyEntry
}

// NewKeyring returns an empty keyring. now is the clock (nil means time.Now);
// tests inject their own.
func NewKeyring(now func() time.Time) *Keyring {
	if now == nil {
		now = time.Now
	}
	return &Keyring{now: now, entries: make(map[keyRef]*keyEntry)}
}

// purge wipes keys whose grace period is over. Caller holds mu.
func (r *Keyring) purge() {
	now := r.now()
	for ref, e := range r.entries {
		if !e.retired.IsZero() && now.Sub(e.retired) >= KeyGrace {
			e.wipe()
			delete(r.entries, ref)
		}
	}
}

// Add stores key as sender's key of key.Class. A key that is not newer than the
// sender's current one is refused (ErrStaleKey), except an exact repeat, which
// is accepted and ignored. The previous current key is retired and wiped after
// KeyGrace.
func (r *Keyring) Add(sender uint8, key SenderKey) error { return r.add(sender, key, false) }

// AddSwitch is Add for the change between the two epoch spaces (host epochs and
// away epochs, see AwayEpochBit): when the sender's current key is in the other
// space, the new key replaces it although its epoch is numerically smaller; the
// old one stays usable for KeyGrace. Within one space it behaves exactly like
// Add. Callers use it only for keys they have already checked belong to the
// space their current mode accepts.
func (r *Keyring) AddSwitch(sender uint8, key SenderKey) error { return r.add(sender, key, true) }

func (r *Keyring) add(sender uint8, key SenderKey, crossOK bool) error {
	if key.Class != ClassRoom && key.Class != ClassShare {
		return ErrStream
	}
	if key.Secret == [32]byte{} {
		return ErrMalformed
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purge()
	ref := keyRef{sender, key.Class, key.Epoch, key.KeyID}
	if e, ok := r.entries[ref]; ok {
		if subtle.ConstantTimeCompare(e.key.Secret[:], key.Secret[:]) == 1 {
			return nil
		}
		return ErrKeyConflict
	}
	var cur *keyEntry
	var curRef keyRef
	count := 0
	for kr, e := range r.entries {
		if kr.sender != sender || kr.class != key.Class {
			continue
		}
		count++
		if e.retired.IsZero() {
			cur, curRef = e, kr
		}
	}
	if cur != nil && !newer(curRef, ref) && !(crossOK && IsAwayEpoch(curRef.epoch) != IsAwayEpoch(ref.epoch)) {
		return ErrStaleKey
	}
	if len(r.entries) >= MaxKeyringEntries {
		return ErrKeyringFull
	}
	if cur != nil {
		cur.retired = r.now()
	}
	r.entries[ref] = &keyEntry{key: key, subs: make(map[StreamType]*recvSub)}
	// Bound the retired keys kept for this stream: drop the oldest retired.
	for count+1 > maxKeysPerStream {
		var oldest keyRef
		var oldestT time.Time
		found := false
		for kr, e := range r.entries {
			if kr.sender != sender || kr.class != key.Class || e.retired.IsZero() {
				continue
			}
			if !found || e.retired.Before(oldestT) {
				oldest, oldestT, found = kr, e.retired, true
			}
		}
		if !found {
			break
		}
		r.entries[oldest].wipe()
		delete(r.entries, oldest)
		count--
	}
	return nil
}

// Open decrypts one packet from sender. epoch is the epoch the caller read from
// the (authenticated) header, keyID and ctr come from ParseSealed, and header
// is the exact AAD the sender used. A packet is accepted once: replays and
// counters more than 1024 behind the newest are refused. Every failure to
// open returns ErrOpen; an unknown key returns ErrNoKey.
func (r *Keyring) Open(sender uint8, stream StreamType, epoch uint32, keyID uint8, ctr uint64, header, ct []byte) ([]byte, error) {
	class, ok := stream.Class()
	if !ok {
		return nil, ErrStream
	}
	if len(header) > MaxHeader || len(ct) < gcmTagLen || len(ct) > MaxPlaintext+gcmTagLen ||
		ctr == 0 || ctr > maxCounter {
		return nil, ErrOpen
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purge()
	e := r.entries[keyRef{sender, class, epoch, keyID}]
	if e == nil {
		return nil, ErrNoKey
	}
	sub := e.subs[stream]
	if sub == nil {
		a, err := streamAEAD(&e.key, stream)
		if err != nil {
			return nil, ErrOpen
		}
		sub = &recvSub{aead: a}
		e.subs[stream] = sub
	}
	if !sub.win.check(ctr) {
		return nil, ErrOpen
	}
	n := contentNonce(stream, ctr)
	pt, err := sub.aead.Open(nil, n[:], ct, header)
	if err != nil || !sub.win.commit(ctr) {
		return nil, ErrOpen
	}
	return pt, nil
}

// OpenPacket is ParseSealed followed by Open.
func (r *Keyring) OpenPacket(sender uint8, stream StreamType, epoch uint32, header, packet []byte) ([]byte, error) {
	keyID, ctr, ct, err := ParseSealed(packet)
	if err != nil {
		return nil, ErrOpen
	}
	return r.Open(sender, stream, epoch, keyID, ctr, header, ct)
}

// RemoveSender wipes every key (room and share) held for sender, at once, with
// no grace period. Call it when the member leaves or is removed.
func (r *Keyring) RemoveSender(sender uint8) { r.remove(sender, 0) }

// RemoveShare wipes the share keys held for sharer, for example when we stop
// watching.
func (r *Keyring) RemoveShare(sharer uint8) { r.remove(sharer, ClassShare) }

func (r *Keyring) remove(sender uint8, class Class) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ref, e := range r.entries {
		if ref.sender == sender && (class == 0 || ref.class == class) {
			e.wipe()
			delete(r.entries, ref)
		}
	}
}

// Len returns the number of keys held (after dropping expired ones).
func (r *Keyring) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purge()
	return len(r.entries)
}

// Wipe removes every key.
func (r *Keyring) Wipe() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ref, e := range r.entries {
		e.wipe()
		delete(r.entries, ref)
	}
}
