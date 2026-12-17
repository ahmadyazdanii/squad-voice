package server

// The relay verifies the owner's signed documents, but the forwarder package
// does not link the end-to-end package (a test enforces it), so that nothing in
// it could ever hold or use a content key. The verification is injected: the
// program that runs the relay (internal/relay) supplies a RelayCrypto built
// on internal/e2e, which has no access to anything but the public documents.

// RegistryFlagJoinWithoutOwner is the registry entry flag "can join while the
// owner is away" (e2e.RegistryCanJoinWithoutOwner; a test checks they agree).
const RegistryFlagJoinWithoutOwner uint16 = 1 << 0

// RegistryEntryInfo is one remembered member of a verified registry.
type RegistryEntryInfo struct {
	X25519 [32]byte
	Flags  uint16
}

// RegistryInfo is what the relay needs from a verified signed registry.
type RegistryInfo struct {
	Room    [8]byte
	Version uint32
	Entries []RegistryEntryInfo
	// MinPass is the lowest issue number of a guest pass that lives: every pass
	// with a lower one is dead for good (the owner's registry says so).
	MinPass uint32
	// Ended are the guest passes the owner ended, oldest first.
	Ended [][8]byte
}

// RulesInfo is what the relay needs from verified signed rules. The policy
// values are 0 everyone, 1 owner only, 2 nobody.
type RulesInfo struct {
	Room           [8]byte
	Version        uint32
	Share, Music   uint8
	VideoLimitKbps uint32
	Locked         bool
}

// PassInfo is what the relay needs from a verified guest pass.
type PassInfo struct {
	Room        [8]byte
	ID          [8]byte
	GuestX25519 [32]byte
	// Issue is the number the owner gave the pass (see RegistryInfo.MinPass).
	Issue uint32
}

// OwnerDocs verifies and tracks the signed documents of one owner and room. It
// never accepts a version that is not newer than the last one committed.
type OwnerDocs interface {
	// CheckRegistry verifies a signed registry (owner key, room, structure) and
	// that its version is newer than the committed one; it records nothing.
	CheckRegistry(signed []byte) (RegistryInfo, error)
	// CommitRegistry records the version; call it after the document is saved.
	CommitRegistry(signed []byte) error
	CheckRules(signed []byte) (RulesInfo, error)
	CommitRules(signed []byte) error
	// CurrentRegistry and CurrentRules return what is committed.
	CurrentRegistry() (RegistryInfo, bool)
	CurrentRules() (RulesInfo, bool)
	// VerifyPass checks a guest pass's signature and room.
	VerifyPass(signed []byte) (PassInfo, error)
}

// RelayCrypto is the signature checking a relay needs.
type RelayCrypto interface {
	// NewDocs pins an owner and room. It is also given the newest saved
	// documents (nil: none), which it must verify and take as committed.
	NewDocs(owner OwnerRecord, registry, rules []byte) (OwnerDocs, error)
	// VerifyBinding reports whether binding proves that the Ed25519 key and the
	// X25519 key belong to one device.
	VerifyBinding(x25519, ed25519 [32]byte, binding []byte) bool
}
