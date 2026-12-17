// Package e2e is the end-to-end cryptographic core of SquadVoice protocol v2
// (see docs/11-e2e-and-relay.md). It is a self-contained library: it holds the
// device identity binding, the host-signed member list, the pairwise Noise
// channels, sender and share keys, and the sealing of content, and nothing in
// it touches the network, the clock (apart from an injectable one) or the UI.
//
// Conventions used throughout:
//   - Every hash, KDF and signature input starts with a versioned, domain
//     separating label (the Label* constants).
//   - Every decoder treats its input as hostile: exact length checks, bounds
//     before allocation, no panics, and (for structured data) a canonical
//     encoding so that a value has exactly one accepted byte string.
//   - Secrets are compared in constant time and wiped when no longer needed
//     where Go allows it.
//   - Failures to decrypt or authenticate return one generic error, so a
//     caller (and through it a network peer) learns nothing about why.
package e2e

import "errors"

// Domain separation labels. They are part of the protocol: changing one
// changes every value derived with it.
const (
	// LabelBinding prefixes the signed identity binding (section 2.1).
	LabelBinding = "squadvoice e2e v2 id"
	// LabelRoster prefixes the signed member list.
	LabelRoster = "squadvoice e2e v2 roster"
	// LabelSig prefixes what a sender signs on every sealed content packet.
	LabelSig = "squadvoice e2e v2 sig"
	// LabelContent is the HKDF info prefix for per-stream content subkeys.
	LabelContent = "squadvoice e2e v2 content"
	// LabelSafety prefixes the safety code hash.
	LabelSafety = "squadvoice sas2"
	// LabelPairPrologue is the Noise prologue of pairwise channels; the 8
	// byte room ID follows it.
	LabelPairPrologue = "squadvoice/2 pair"
)

// Errors. Decrypt and authentication failures are deliberately all ErrOpen.
var (
	// ErrMalformed means the input is not a valid encoding.
	ErrMalformed = errors.New("e2e: malformed message")
	// ErrBadSignature means a signature did not verify.
	ErrBadSignature = errors.New("e2e: bad signature")
	// ErrOpen means a packet or message could not be opened: wrong key, wrong
	// header, tampered, or replayed. No further detail is given on purpose.
	ErrOpen = errors.New("e2e: cannot open")
	// ErrNoKey means no key is held for the (sender, stream class, epoch, key
	// ID) of a packet. It leaks nothing about the packet and lets a caller
	// ask for the key.
	ErrNoKey = errors.New("e2e: no key for packet")
	// ErrRekey means a key has been used for the maximum number of packets and
	// a new one must be made.
	ErrRekey = errors.New("e2e: key exhausted, rekey needed")
	// ErrTooLarge means an input exceeds the size bound.
	ErrTooLarge = errors.New("e2e: message too large")
)
