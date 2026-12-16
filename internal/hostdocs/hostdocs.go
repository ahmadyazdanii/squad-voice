// Package hostdocs keeps the two documents a host signs for its room: the
// registry of remembered members and the room rules (docs/11, section 11.7.1).
// They are made from what the host already stores (members.json and the room
// settings), signed with the device's Ed25519 key, given a version number that
// never goes back (the counters live in room.json, see roomstate) and written
// to disk so that a restart continues with the newest version. In local mode
// nothing else uses them yet; the relay phases hand them to members and to the
// relay. The files hold no secret: anyone may read them, only the owner can
// sign.
package hostdocs

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/e2e"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
)

// File names, in the host's data directory.
const (
	RegistryFile = "registry.sig"
	RulesFile    = "rules.sig"
)

// FallbackName is the name given to a remembered member whose stored name is
// empty or not a valid name (members remembered by protocol v1 may have none).
const FallbackName = "Member"

// Versions hands out the version numbers (roomstate.State implements it).
type Versions interface {
	NextRegistryVersion() (uint32, error)
	NextRulesVersion() (uint32, error)
	AdoptVersions(registry, rules uint32) error
}

// Rules are the room rules as the host's settings hold them.
type Rules struct {
	Share, Music   e2e.Policy
	VideoLimitKbps int
	Locked         bool
}

// Docs is the current registry and rules of one host. It is safe for
// concurrent use.
type Docs struct {
	mu   sync.Mutex
	dir  string // empty: memory only
	room e2e.RoomID
	id   e2e.PublicIdentity
	sign ed25519.PrivateKey
	ver  Versions

	regTr     *e2e.RegistryTracker
	rulesTr   *e2e.RulesTracker
	regSigned []byte
	rulesSign []byte
	// ended are the guest passes the owner ended, oldest first (the newest
	// MaxEnded); they travel in the registry.
	ended []e2e.PassID
}

// MaxEnded is how many ended passes the registry carries.
const MaxEnded = e2e.MaxEndedPassesInRegistry

// Open loads the documents stored in dir (a missing, damaged or foreign file is
// ignored: the next update signs a new one with a higher version).
func Open(dir string, room e2e.RoomID, id e2e.PublicIdentity, sign ed25519.PrivateKey, ver Versions) (*Docs, error) {
	if len(sign) != ed25519.PrivateKeySize || !bytes.Equal(sign.Public().(ed25519.PublicKey), id.Ed25519) {
		return nil, errors.New("hostdocs: signing key is not the identity's key")
	}
	d := &Docs{dir: dir, room: room, id: id, sign: sign, ver: ver,
		regTr: e2e.NewRegistryTracker(room, id), rulesTr: e2e.NewRulesTracker(room, id)}
	if dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, RegistryFile)); err == nil {
			_ = d.adoptRegistryLocked(b, false)
		}
		if b, err := os.ReadFile(filepath.Join(dir, RulesFile)); err == nil {
			_ = d.adoptRulesLocked(b, false)
		}
	}
	return d, d.adoptVersions()
}

func (d *Docs) adoptVersions() error {
	var rv, ru uint32
	if r := d.regTr.Current(); r != nil {
		rv = r.Version
	}
	if r := d.rulesTr.Current(); r != nil {
		ru = r.Version
	}
	return d.ver.AdoptVersions(rv, ru)
}

func (d *Docs) adoptRegistryLocked(signed []byte, persist bool) error {
	r, err := d.regTr.Accept(signed)
	if err != nil {
		return err
	}
	d.regSigned = bytes.Clone(signed)
	d.ended = append([]e2e.PassID(nil), r.Ended...)
	if persist {
		return d.write(RegistryFile, signed)
	}
	return nil
}

func (d *Docs) adoptRulesLocked(signed []byte, persist bool) error {
	if _, err := d.rulesTr.Accept(signed); err != nil {
		return err
	}
	d.rulesSign = bytes.Clone(signed)
	if persist {
		return d.write(RulesFile, signed)
	}
	return nil
}

func (d *Docs) write(name string, b []byte) error {
	if d.dir == "" {
		return nil
	}
	return atomicfile.Write(filepath.Join(d.dir, name), b, 0o600)
}

// MaxEntries is how many remembered members the registry can hold.
const MaxEntries = e2e.MaxRegistryEntries

// EntriesOf builds the registry entries for the remembered members: those whose
// signing key is known (a v1 member has none until it joins again), the newest
// MaxEntries of them, in the canonical order.
func EntriesOf(list []members.Member) []e2e.RegistryEntry {
	cand := make([]members.Member, 0, len(list))
	for _, m := range list {
		if len(m.Sign) == ed25519.PublicKeySize {
			cand = append(cand, m)
		}
	}
	// The newest first, so that a full registry drops the oldest.
	sort.SliceStable(cand, func(i, j int) bool { return cand[i].Added.After(cand[j].Added) })
	seenSign := map[string]bool{}
	var out []e2e.RegistryEntry
	for _, m := range cand {
		if len(out) >= MaxEntries || seenSign[string(m.Sign)] {
			continue
		}
		seenSign[string(m.Sign)] = true
		name := proto.SanitizeName(m.Name)
		if name == "" {
			name = FallbackName
		}
		flags := e2e.RegistryCanJoinWithoutOwner
		if m.NeedsOwner {
			flags = 0
		}
		out = append(out, e2e.RegistryEntry{
			Identity: e2e.PublicIdentity{X25519: m.Key, Ed25519: bytes.Clone(m.Sign)}, Name: name, Flags: flags,
		})
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Identity.X25519[:], out[j].Identity.X25519[:]) < 0 })
	return out
}

func sameEnded(a, b []e2e.PassID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameEntries(a, b []e2e.RegistryEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Flags != b[i].Flags || !a[i].Identity.Equal(b[i].Identity) {
			return false
		}
	}
	return true
}

// UpdateRegistry makes the registry say what list says. If nothing changed it
// does nothing; otherwise it signs a new version, stores it and reports true.
func (d *Docs) UpdateRegistry(list []members.Member) (bool, error) {
	entries := EntriesOf(list)
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur := d.regTr.Current(); cur != nil && sameEntries(cur.Entries, entries) && sameEnded(cur.Ended, d.ended) {
		return false, nil
	}
	return d.signRegistryLocked(entries)
}

func (d *Docs) signRegistryLocked(entries []e2e.RegistryEntry) (bool, error) {
	v, err := d.ver.NextRegistryVersion()
	if err != nil {
		return false, err
	}
	r := &e2e.Registry{Room: d.room, Version: v, Owner: d.id, Entries: entries, Ended: append([]e2e.PassID(nil), d.ended...)}
	signed, err := r.Sign(d.sign)
	if err != nil {
		return false, err
	}
	if err := d.adoptRegistryLocked(signed, true); err != nil {
		return false, err
	}
	return true, nil
}

// EndPass records that a guest pass ended (its guest was kicked or left or the
// owner gave up on it) and signs a new registry version that carries it, so that
// every member and the relay refuse the pass from then on. The newest MaxEnded
// IDs are kept. Ending a pass twice changes nothing (false, nil).
func (d *Docs) EndPass(id e2e.PassID) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range d.ended {
		if e == id {
			return false, nil
		}
	}
	old := d.ended
	d.ended = append(append([]e2e.PassID(nil), d.ended...), id)
	if len(d.ended) > MaxEnded {
		d.ended = d.ended[len(d.ended)-MaxEnded:]
	}
	var entries []e2e.RegistryEntry
	if cur := d.regTr.Current(); cur != nil {
		entries = cur.Entries
	}
	ok, err := d.signRegistryLocked(entries)
	if err != nil {
		d.ended = old
	}
	return ok, err
}

// EndedPass reports whether the registry carries the pass as ended.
func (d *Docs) EndedPass(id e2e.PassID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range d.ended {
		if e == id {
			return true
		}
	}
	return false
}

// UpdateRules makes the rules say what r says, like UpdateRegistry.
func (d *Docs) UpdateRules(r Rules) (bool, error) {
	limit := uint32(0)
	if r.VideoLimitKbps > 0 {
		limit = uint32(r.VideoLimitKbps)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur := d.rulesTr.Current(); cur != nil && cur.Share == r.Share && cur.Music == r.Music &&
		cur.VideoLimitKbps == limit && cur.Locked == r.Locked {
		return false, nil
	}
	v, err := d.ver.NextRulesVersion()
	if err != nil {
		return false, err
	}
	doc := &e2e.Rules{Room: d.room, Version: v, Owner: d.id, Share: r.Share, Music: r.Music, VideoLimitKbps: limit, Locked: r.Locked}
	signed, err := doc.Sign(d.sign)
	if err != nil {
		return false, err
	}
	if err := d.adoptRulesLocked(signed, true); err != nil {
		return false, err
	}
	return true, nil
}

// Registry returns the newest signed registry (nil: none yet).
func (d *Docs) Registry() (signed []byte, r *e2e.Registry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return bytes.Clone(d.regSigned), d.regTr.Current()
}

// Rules returns the newest signed rules (nil: none yet).
func (d *Docs) Rules() (signed []byte, r *e2e.Rules) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return bytes.Clone(d.rulesSign), d.rulesTr.Current()
}

// Adopt takes documents carried over from an earlier run (a resume state). A
// document that is invalid, for another room or owner, or not newer than what
// is held is ignored; the version counters are raised to what was adopted.
func (d *Docs) Adopt(registry, rules []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(registry) > 0 {
		_ = d.adoptRegistryLocked(registry, true)
	}
	if len(rules) > 0 {
		_ = d.adoptRulesLocked(rules, true)
	}
	return d.adoptVersions()
}
