// Package hostdocs keeps the documents a host signs for its room: the name of a
// room on a relay (docs/14, 14.14), the registry of remembered members and the
// room rules (docs/11, section 11.7.1).
// They are made from what the host already stores (members.json and the room
// settings), signed with the device's Ed25519 key, given a version number that
// never goes back (the counters live in room.json, see roomstate) and written
// to disk so that a restart continues with the newest version. In local mode
// nothing else uses them yet; the relay phases hand them to members and to the
// relay. The files hold no secret: anyone may read them, only the owner can
// sign.
//
// The owner also issues the guest passes of the people it allows once. Every
// pass gets an issue number from a counter stored ahead of use; the registry
// carries MinPass, the lowest number of a pass that lives, and lists by ID only
// the passes that ended at or above it, so that no pass can ever come back to
// life because the list of ended IDs had to be cut. The passes that have not
// ended are kept in a small file next to registry.sig (PassesFile).
package hostdocs

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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
	NameFile     = "roomname.sig"
	// PassesFile holds the guest passes that were issued and have not ended, and
	// the ended ones that the registry's MinPass does not cover yet.
	PassesFile = "guestpasses.json"
)

// FallbackName is the name given to a remembered member whose stored name is
// empty or not a valid name (members remembered by protocol v1 may have none).
const FallbackName = "Member"

// Versions hands out the version numbers (roomstate.State implements it).
type Versions interface {
	NextRegistryVersion() (uint32, error)
	NextRulesVersion() (uint32, error)
	AdoptVersions(registry, rules uint32) error
	// NextNameVersion and AdoptNameVersion are the same for the room name.
	NextNameVersion() (uint32, error)
	AdoptNameVersion(version uint32) error
	// NextPassIssue hands out the issue number of a guest pass (never 0, above
	// every number handed out before, stored ahead of use). LastPassIssue is the
	// highest number that may have been handed out.
	NextPassIssue() (uint32, error)
	LastPassIssue() uint32
}

// Rules are the room rules as the host's settings hold them.
type Rules struct {
	Share, Music   e2e.Policy
	VideoLimitKbps int
	Locked         bool
}

// LivePass is a guest pass that was issued and has not ended.
type LivePass struct {
	ID     e2e.PassID
	Issue  uint32
	Guest  e2e.PublicIdentity
	Name   string
	Signed []byte
}

// unknownIssue is the issue number of an ended pass the owner knows only by its
// ID (listed in a registry it read back, with no record of its number): it is
// never dropped because the minimum rose.
const unknownIssue = ^uint32(0)

type endedPass struct {
	id    e2e.PassID
	issue uint32
}

// Docs is the current name, registry and rules of one host, and the guest passes it
// issued. It is safe for concurrent use.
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
	nameTr    *e2e.RoomNameTracker
	nameSign  []byte
	// live are the passes that were issued and have not ended, by issue number.
	live []LivePass
	// ended are the passes that ended at or above minPass, oldest first; their IDs
	// travel in the registry.
	ended []endedPass
	// minPass is the lowest issue number of a pass that lives (it never goes back).
	minPass uint32
}

// MaxEnded is how many ended passes the registry carries.
const MaxEnded = e2e.MaxEndedPassesInRegistry

// maxLive bounds the passes the file may hold.
const maxLive = 256

// Open loads the documents stored in dir (a missing, damaged or foreign file is
// ignored: the next update signs a new one with a higher version). A missing or
// damaged file of passes counts as no passes at all, and then every pass that was
// ever issued is dead: the minimum goes to the next number to be issued.
func Open(dir string, room e2e.RoomID, id e2e.PublicIdentity, sign ed25519.PrivateKey, ver Versions) (*Docs, error) {
	return open(dir, room, id, sign, ver, false)
}

// DamagedError names a stored file that OpenStrict cannot use.
type DamagedError struct{ File string }

func (e *DamagedError) Error() string { return "hostdocs: damaged file " + e.File }

// OpenStrict is Open that refuses a file that is there and cannot be used
// (damaged, or signed for another room or by another owner) with a DamagedError,
// instead of starting over without it. A missing file is no error.
func OpenStrict(dir string, room e2e.RoomID, id e2e.PublicIdentity, sign ed25519.PrivateKey, ver Versions) (*Docs, error) {
	return open(dir, room, id, sign, ver, true)
}

func open(dir string, room e2e.RoomID, id e2e.PublicIdentity, sign ed25519.PrivateKey, ver Versions, strict bool) (*Docs, error) {
	if len(sign) != ed25519.PrivateKeySize || !bytes.Equal(sign.Public().(ed25519.PublicKey), id.Ed25519) {
		return nil, errors.New("hostdocs: signing key is not the identity's key")
	}
	d := &Docs{dir: dir, room: room, id: id, sign: sign, ver: ver,
		regTr: e2e.NewRegistryTracker(room, id), rulesTr: e2e.NewRulesTracker(room, id), nameTr: e2e.NewRoomNameTracker(room, id)}
	if dir != "" {
		for _, f := range []struct {
			name string
			use  func([]byte) error
		}{
			{RegistryFile, func(b []byte) error { return d.adoptRegistryLocked(b, false) }},
			{RulesFile, func(b []byte) error { return d.adoptRulesLocked(b, false) }},
			{NameFile, func(b []byte) error { return d.adoptNameLocked(b, false) }},
			{PassesFile, func(b []byte) error {
				if !strict {
					return nil // loadPassesLocked decides
				}
				_, _, err := d.parsePasses(b)
				return err
			}},
		} {
			b, err := os.ReadFile(filepath.Join(dir, f.name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err == nil {
				err = f.use(b)
			}
			if err != nil && strict {
				return nil, &DamagedError{File: f.name}
			}
		}
	}
	d.loadPassesLocked()
	if n := d.nameTr.Current(); n != nil {
		if err := d.ver.AdoptNameVersion(n.Version); err != nil {
			return d, err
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
	d.minPass = max(d.minPass, r.MinPass)
	// The registry lists the ended passes by ID; the numbers are what was kept.
	// Whatever ended here and is not in the registry yet stays ended.
	known := make(map[e2e.PassID]uint32, len(d.ended))
	for _, e := range d.ended {
		known[e.id] = e.issue
	}
	listed := make(map[e2e.PassID]bool, len(r.Ended))
	old := d.ended
	d.ended = nil
	for _, id := range r.Ended {
		n, ok := known[id]
		if !ok {
			n = unknownIssue
		}
		listed[id] = true
		d.ended = append(d.ended, endedPass{id, n})
	}
	for _, e := range old {
		if !listed[e.id] {
			d.ended = append(d.ended, e)
		}
	}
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

func (d *Docs) adoptNameLocked(signed []byte, persist bool) error {
	if _, err := d.nameTr.Accept(signed); err != nil {
		return err
	}
	d.nameSign = bytes.Clone(signed)
	if persist {
		return d.write(NameFile, signed)
	}
	return nil
}

// RoomName returns the signed document that gives the room this name, signing a
// new version only when the name differs from the last one. An empty name gives
// none: what was signed before is not handed out.
func (d *Docs) RoomName(name string) ([]byte, error) {
	name = proto.SanitizeText(name, proto.MaxNameBytes)
	if name == "" {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur := d.nameTr.Current(); cur != nil && cur.Name == name {
		return bytes.Clone(d.nameSign), nil
	}
	v, err := d.ver.NextNameVersion()
	if err != nil {
		return nil, err
	}
	doc := &e2e.RoomName{Room: d.room, Version: v, Owner: d.id, Name: name}
	signed, err := doc.Sign(d.sign)
	if err != nil {
		return nil, err
	}
	// Handed out only once it is on disk.
	if err := d.write(NameFile, signed); err != nil {
		return nil, err
	}
	if err := d.adoptNameLocked(signed, false); err != nil {
		return nil, err
	}
	return signed, nil
}

func (d *Docs) write(name string, b []byte) error {
	if d.dir == "" {
		return nil
	}
	return atomicfile.Write(filepath.Join(d.dir, name), b, 0o600)
}

// ---- guest passes ---------------------------------------------------------------

// passesFile is the stored form of the passes: versioned, strictly parsed.
type passesFile struct {
	Version int          `json:"version"`
	Live    []string     `json:"live"`  // signed passes, hex
	Ended   []endedEntry `json:"ended"` // ended passes the minimum does not cover
}

type endedEntry struct {
	ID    string `json:"id"`
	Issue uint32 `json:"issue"`
}

func (d *Docs) writePassesLocked() error {
	if d.dir == "" {
		return nil
	}
	f := passesFile{Version: 1, Live: []string{}, Ended: []endedEntry{}}
	for _, p := range d.live {
		f.Live = append(f.Live, hex.EncodeToString(p.Signed))
	}
	for _, e := range d.ended {
		f.Ended = append(f.Ended, endedEntry{ID: hex.EncodeToString(e.id[:]), Issue: e.issue})
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return d.write(PassesFile, b)
}

// parsePasses reads the stored passes strictly: any defect means the file is
// not trusted at all.
func (d *Docs) parsePasses(data []byte) (live []LivePass, ended []endedPass, err error) {
	bad := errors.New("hostdocs: damaged passes file")
	if len(data) > 1<<20 {
		return nil, nil, bad
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f passesFile
	if err := dec.Decode(&f); err != nil || f.Version != 1 {
		return nil, nil, bad
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, bad // trailing data
	}
	last := d.ver.LastPassIssue()
	if len(f.Live) > maxLive || len(f.Ended) > maxLive {
		return nil, nil, bad
	}
	seen := map[e2e.PassID]bool{}
	for _, h := range f.Live {
		b, err := hex.DecodeString(h)
		if err != nil {
			return nil, nil, bad
		}
		p, err := e2e.VerifyGuestPass(b, d.room, d.id.Ed25519)
		if err != nil || p.Issue == 0 || p.Issue > last || seen[p.ID] {
			return nil, nil, bad
		}
		seen[p.ID] = true
		live = append(live, LivePass{ID: p.ID, Issue: p.Issue, Guest: p.Guest, Name: p.Name, Signed: b})
	}
	for _, e := range f.Ended {
		b, err := hex.DecodeString(e.ID)
		var id e2e.PassID
		if err != nil || len(b) != len(id) || e.Issue == 0 || (e.Issue != unknownIssue && e.Issue > last) {
			return nil, nil, bad
		}
		copy(id[:], b)
		if seen[id] {
			return nil, nil, bad
		}
		seen[id] = true
		ended = append(ended, endedPass{id, e.Issue})
	}
	sort.SliceStable(live, func(i, j int) bool { return live[i].Issue < live[j].Issue })
	return live, ended, nil
}

// loadPassesLocked reads the passes file. A missing or damaged file counts as no
// passes, and then no pass that was ever issued lives: the minimum goes to the
// next number. Passes the registry ends (it may be newer than the file) end here
// too.
func (d *Docs) loadPassesLocked() {
	if d.dir == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(d.dir, PassesFile))
	var live []LivePass
	var ended []endedPass
	if err == nil {
		live, ended, err = d.parsePasses(data)
	}
	if err != nil {
		d.live, d.ended = nil, nil
		d.minPass = max(d.minPass, d.ver.LastPassIssue()+1)
		d.ended = d.registryEndedLocked()
		_ = d.writePassesLocked()
		return
	}
	// The ended passes the registry lists and the file does not know by number.
	regEnded := d.registryEndedLocked()
	have := map[e2e.PassID]bool{}
	for _, e := range ended {
		have[e.id] = true
	}
	for _, e := range regEnded {
		if !have[e.id] {
			ended = append(ended, e)
		}
	}
	reg := d.regTr.Current()
	for _, p := range live {
		if p.Issue < d.minPass {
			continue // dead by number: nothing to remember
		}
		if reg != nil && reg.EndsPass(&e2e.GuestPass{ID: p.ID, Issue: p.Issue}) {
			ended = append(ended, endedPass{p.ID, p.Issue})
			continue
		}
		d.live = append(d.live, p)
	}
	d.ended = ended
	d.recomputeLocked()
	_ = d.writePassesLocked()
}

// registryEndedLocked returns the ended passes of the held registry, with the
// numbers this owner knows for them.
func (d *Docs) registryEndedLocked() []endedPass {
	r := d.regTr.Current()
	if r == nil {
		return nil
	}
	known := map[e2e.PassID]uint32{}
	for _, e := range d.ended {
		known[e.id] = e.issue
	}
	var out []endedPass
	for _, id := range r.Ended {
		n, ok := known[id]
		if !ok {
			n = unknownIssue
		}
		out = append(out, endedPass{id, n})
	}
	return out
}

// recomputeLocked raises the minimum to the lowest issue number of a live pass
// (the next number to be issued if there is none) and drops the ended passes
// below it. If more passes ended above the minimum than the registry can list,
// the oldest live pass ends too, which raises the minimum, until the rest fits:
// a pass is never left alive by forgetting an ended one. It returns the live
// passes it ended that way. Entries known by ID only, which cannot be dropped by
// number, are cut oldest first as a last resort (they cannot be live: the owner
// issued no pass it does not know).
func (d *Docs) recomputeLocked() (forced []e2e.PassID) {
	for {
		lowest := d.ver.LastPassIssue() + 1
		if len(d.live) > 0 {
			lowest = d.live[0].Issue
		}
		d.minPass = max(d.minPass, lowest)
		kept := d.ended[:0:0]
		for _, e := range d.ended {
			if e.issue >= d.minPass {
				kept = append(kept, e)
			}
		}
		d.ended = kept
		if len(d.ended) <= MaxEnded {
			return forced
		}
		if len(d.live) == 0 {
			d.ended = d.ended[len(d.ended)-MaxEnded:]
			return forced
		}
		p := d.live[0]
		d.live = d.live[1:]
		d.ended = append(d.ended, endedPass{p.ID, p.Issue})
		forced = append(forced, p.ID)
	}
}

// IssuePass signs a guest pass for a person the owner allows once, with the next
// issue number, and records it as live (on disk first). The registry cannot kill
// it in between: numbers and records are made under one lock.
func (d *Docs) IssuePass(guest e2e.PublicIdentity, name string) (signed []byte, id e2e.PassID, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err = rand.Read(id[:]); err != nil {
		return nil, id, err
	}
	issue, err := d.ver.NextPassIssue()
	if err != nil {
		return nil, id, err
	}
	p := &e2e.GuestPass{Room: d.room, ID: id, Issue: issue, Guest: guest, Name: name}
	if signed, err = p.Sign(d.sign); err != nil {
		return nil, id, err
	}
	d.live = append(d.live, LivePass{ID: id, Issue: issue, Guest: guest, Name: name, Signed: bytes.Clone(signed)})
	if err := d.writePassesLocked(); err != nil {
		d.live = d.live[:len(d.live)-1]
		return nil, id, err
	}
	return signed, id, nil
}

// LivePasses returns the passes that were issued and have not ended, lowest
// issue number first.
func (d *Docs) LivePasses() []LivePass {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]LivePass, len(d.live))
	for i, p := range d.live {
		p.Signed = bytes.Clone(p.Signed)
		out[i] = p
	}
	return out
}

// MinPass returns the lowest issue number of a pass that lives.
func (d *Docs) MinPass() uint32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.minPass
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

func (d *Docs) endedIDsLocked() []e2e.PassID {
	out := make([]e2e.PassID, len(d.ended))
	for i, e := range d.ended {
		out[i] = e.id
	}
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
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.updateRegistryLocked(list)
}

// UpdateRegistryFrom is UpdateRegistry with the list taken under the lock of the
// documents, so that of two callers the one that signs last also read the
// members last: a person who was just removed cannot come back with a higher
// version. It returns the newest signed registry. list must not call the Docs.
func (d *Docs) UpdateRegistryFrom(list func() []members.Member) (signed []byte, r *e2e.Registry, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.updateRegistryLocked(list()); err != nil {
		return nil, nil, err
	}
	return bytes.Clone(d.regSigned), d.regTr.Current(), nil
}

func (d *Docs) updateRegistryLocked(list []members.Member) (bool, error) {
	entries := EntriesOf(list)
	d.recomputeLocked()
	if cur := d.regTr.Current(); cur != nil && sameEntries(cur.Entries, entries) &&
		sameEnded(cur.Ended, d.endedIDsLocked()) && cur.MinPass == d.minPass {
		return false, nil
	}
	return d.signRegistryLocked(entries)
}

func (d *Docs) signRegistryLocked(entries []e2e.RegistryEntry) (bool, error) {
	v, err := d.ver.NextRegistryVersion()
	if err != nil {
		return false, err
	}
	r := &e2e.Registry{Room: d.room, Version: v, Owner: d.id, Entries: entries, MinPass: d.minPass, Ended: d.endedIDsLocked()}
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
// owner gave up on it) and signs a new registry version that lists it (and the
// new minimum), so that every member and the relay refuse the pass from then
// on. Ending a pass twice changes nothing (false). If so many passes ended above
// the minimum that the registry cannot list them all, the oldest live passes end
// too, which raises the minimum: they are returned, so that the caller can send
// their guests away. The passes file is written first, so a crash in between
// leaves the pass ended.
func (d *Docs) EndPass(id e2e.PassID) (changed bool, forced []e2e.PassID, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range d.ended {
		if e.id == id {
			return false, nil, nil
		}
	}
	issue := unknownIssue
	for i, p := range d.live {
		if p.ID == id {
			issue = p.Issue
			d.live = append(d.live[:i:i], d.live[i+1:]...)
			break
		}
	}
	d.ended = append(d.ended, endedPass{id, issue})
	forced = d.recomputeLocked()
	if err := d.writePassesLocked(); err != nil {
		return true, forced, err
	}
	var entries []e2e.RegistryEntry
	if cur := d.regTr.Current(); cur != nil {
		entries = cur.Entries
	}
	ok, err := d.signRegistryLocked(entries)
	return ok, forced, err
}

// EndedPass reports whether the registry carries the pass as ended.
func (d *Docs) EndedPass(id e2e.PassID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range d.ended {
		if e.id == id {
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
		d.recomputeLocked()
	}
	if len(rules) > 0 {
		_ = d.adoptRulesLocked(rules, true)
	}
	return d.adoptVersions()
}

// PassEnded reports whether the pass is dead: below the minimum, or ended and
// listed above it.
func (d *Docs) PassEnded(p *e2e.GuestPass) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.Issue < d.minPass {
		return true
	}
	for _, e := range d.ended {
		if e.id == p.ID {
			return true
		}
	}
	return false
}
