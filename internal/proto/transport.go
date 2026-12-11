package proto

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

// Errors returned by Session.
var (
	ErrCounterExhausted = errors.New("proto: send counter exhausted")
	ErrAuth             = errors.New("proto: datagram rejected")
	ErrTooLarge         = errors.New("proto: payload too large")
)

// Session is the symmetric state of an established handshake. The send and
// receive paths each have their own lock, so concurrent senders on one
// session always get distinct counters (a GCM nonce is never reused).
type Session struct {
	ID uint32

	handshakeHash []byte

	sendMu  sync.Mutex
	send    cipher.AEAD
	sendCtr uint32
	sNonce  [12]byte
	sAAD    [DataHeaderLen]byte

	recvMu sync.Mutex
	recv   cipher.AEAD
	win    ReplayWindow
	rNonce [12]byte
	loss   LossMeter
}

func newGCM(key [32]byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func newSession(id uint32, sendKey, recvKey [32]byte, hash []byte) (*Session, error) {
	s := &Session{ID: id, handshakeHash: append([]byte(nil), hash...)}
	var err error
	if s.send, err = newGCM(sendKey); err != nil {
		return nil, err
	}
	if s.recv, err = newGCM(recvKey); err != nil {
		return nil, err
	}
	return s, nil
}

// SafetyCode returns the code to show to the user for this session.
func (s *Session) SafetyCode() string { return SafetyCode(s.handshakeHash) }

// MaxCounter is the last counter value that may be used; reaching it ends the
// session.
const MaxCounter = 0xFFFFFFFF

// AppendData seals payload as a Data datagram and appends it to dst. It does
// not allocate when dst has enough capacity.
func (s *Session) AppendData(dst, payload []byte) ([]byte, error) {
	if len(payload) > MaxPlaintext {
		return dst, ErrTooLarge
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.sendCtr >= MaxCounter-1 {
		return dst, ErrCounterExhausted
	}
	s.sendCtr++
	ctr := s.sendCtr
	s.sAAD[0] = TypeData
	binary.BigEndian.PutUint32(s.sAAD[1:], s.ID)
	binary.BigEndian.PutUint32(s.sAAD[5:], ctr)
	binary.BigEndian.PutUint32(s.sNonce[8:], ctr)
	dst = append(dst, s.sAAD[:]...)
	return s.send.Seal(dst, s.sNonce[:], payload, s.sAAD[:]), nil
}

// SendCounter returns the number of datagrams sealed so far.
func (s *Session) SendCounter() uint32 {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.sendCtr
}

// DatagramSessionID extracts the session ID of a Data datagram.
func DatagramSessionID(d []byte) (uint32, bool) {
	if len(d) < DataHeaderLen+TagLen || len(d) > MaxDatagram || d[0] != TypeData {
		return 0, false
	}
	return binary.BigEndian.Uint32(d[1:]), true
}

// Open authenticates and decrypts a Data datagram. The plaintext is appended
// to dst; dst may alias the ciphertext (pass d[DataHeaderLen:DataHeaderLen])
// to decrypt in place without allocating. newest reports whether the counter
// is the highest seen so far (the condition for adopting a new peer address).
// Replays and forgeries return ErrAuth.
func (s *Session) Open(dst, d []byte) (plain []byte, newest bool, err error) {
	id, ok := DatagramSessionID(d)
	if !ok || id != s.ID {
		return nil, false, ErrAuth
	}
	ctr := binary.BigEndian.Uint32(d[5:])
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	if !s.win.Check(ctr) {
		return nil, false, ErrAuth
	}
	binary.BigEndian.PutUint32(s.rNonce[8:], ctr)
	plain, err = s.recv.Open(dst, s.rNonce[:], d[DataHeaderLen:], d[:DataHeaderLen])
	if err != nil {
		return nil, false, ErrAuth
	}
	// Commit only after authentication so forged packets cannot burn the window.
	_, newest = s.win.Commit(ctr)
	s.loss.Observe(ctr, time.Now().UnixNano())
	return plain, newest, nil
}

// RecvLoss returns the loss of the receive direction over the last
// LossWindow seconds, measured from the packet counter (see LossMeter). ok is
// false until enough packets were expected.
func (s *Session) RecvLoss(now time.Time) (pct int, ok bool) {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	return s.loss.Percent(now.UnixNano())
}
