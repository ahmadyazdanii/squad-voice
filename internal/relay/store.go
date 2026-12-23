// Package relay is the program logic of squadvoice-relay: the state directory,
// the command line and the run loop around internal/server's relay mode (see
// docs/12-relay.md). It imports nothing that is specific to Windows.
package relay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
)

// File names in the data directory. Everything is mode 0600 in a 0700
// directory. Nothing holds content or names. The owner, the claim code and the
// status are the relay's; the other state files are the first room's, and every
// further room has its own set in a directory under RoomsDir.
const (
	KeyFile      = "relay.key"    // the relay's X25519 private key
	ConfigFile   = "config.json"  // the public addresses and the port
	OwnerFile    = "owner.json"   // the owner's public keys and room ID
	ClaimFile    = "claim.json"   // a pending claim code (hashes only)
	RegistryFile = "registry.sig" // newest owner-signed registry
	RulesFile    = "rules.sig"    // newest owner-signed rules
	InvitesFile  = "invites.json" // active invites, secrets included
	PassesFile   = "passes.json"  // active and ended guest passes
	StatusFile   = "status.json"  // written by a running relay, counts only
	maxFileSize  = 1 << 20
	formatNumber = 1
)

// ClaimTTL is how long a claim code stays valid.
const ClaimTTL = 10 * time.Minute

// ErrNotInitialized means the data directory holds no relay key.
var ErrNotInitialized = errors.New("relay: not initialised (run `squadvoice-relay init`)")

// ErrCorrupt wraps every failure to read saved state. The relay refuses to
// start on it: it never replaces damaged state with an empty one, because an
// empty state is an unclaimed relay.
var ErrCorrupt = errors.New("relay: saved state is damaged")

// Store is the state directory. It implements server.RelayStore.
type Store struct {
	dir string
	sys System
	// ro is a store opened to look only: it creates nothing, changes no mode and
	// writes no file (the status and address commands).
	ro bool
}

// OpenDir prepares dir (created with mode 0700; an existing one must not be
// accessible to others) and returns the store, for a command that writes. It
// reads nothing. A user who is neither root nor the owner of an existing
// directory is refused (ErrNotDirOwner); what root writes is handed to the
// directory's owner.
func OpenDir(dir string) (*Store, error) { return OpenDirWith(dir, DefaultSystem) }

// DefaultSystem is what OpenDir and the commands use. Tests of the rules for
// root and for the wrong user replace it (and restore it).
var DefaultSystem System = realSystem{}

// OpenDirReadOnly opens an existing directory to read it. It never creates or
// changes anything: no directory, no file, no mode.
func OpenDirReadOnly(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("relay: no data directory")
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("relay: %s is not a directory", dir)
	}
	return &Store{dir: dir, sys: DefaultSystem, ro: true}, nil
}

// OpenDirWith is OpenDir with the system calls given (tests).
func OpenDirWith(dir string, sys System) (*Store, error) {
	if dir == "" {
		return nil, errors.New("relay: no data directory")
	}
	if _, err := os.Stat(dir); err == nil {
		if err := checkWriter(sys, dir); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := tighten(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir, sys: sys}, nil
}

// tighten makes sure path is not accessible to group and others (Unix only).
func tighten(path string, perm fs.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(path, perm); err != nil {
		return fmt.Errorf("relay: %s is accessible to others and cannot be fixed: %w", path, err)
	}
	return nil
}

func (s *Store) path(name string) string { return filepath.Join(s.dir, name) }

// Dir returns the directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) write(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.writeFile(name, append(b, '\n'), true)
}

// writeFile replaces name with data so that a crash never leaves a torn file:
// a temporary file in the directory, handed to the directory's owner when root
// writes it (a file of root in a directory of the service user would not be
// readable by the relay), synced, renamed, and then the directory synced
// (durable) so that the rename itself survives a power loss. The status file,
// which is written every few seconds and is worth nothing after a crash, skips
// the last step.
func (s *Store) writeFile(name string, data []byte, durable bool) error {
	if s.ro {
		return errors.New("relay: the data directory was opened read-only")
	}
	f, err := os.CreateTemp(s.dir, name+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := s.handOver(tmp); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := replaceFile(tmp, s.path(name)); err != nil {
		return err
	}
	ok = true
	if durable {
		return s.sys.SyncDir(s.dir)
	}
	return nil
}

// replaceFile renames tmp over dst. On Windows a file that another reader has
// open (the running relay reads the claim file every second) cannot be
// replaced and the rename fails with "Access is denied" until the reader closes
// it, so the rename is tried again for a short while there. On Linux, where the
// relay runs, a rename always replaces the file at once.
func replaceFile(tmp, dst string) error {
	err := os.Rename(tmp, dst)
	for i := 0; err != nil && runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) && i < 40; i++ {
		time.Sleep(25 * time.Millisecond)
		err = os.Rename(tmp, dst)
	}
	return err
}

// handOver gives a file that root wrote to the owner and group of the data
// directory. Files of any other user already belong to the right one.
func (s *Store) handOver(path string) error {
	if s.sys.Euid() != 0 {
		return nil
	}
	uid, gid, ok := s.sys.DirOwner(s.dir)
	if !ok || (uid == 0 && gid == 0) {
		return nil
	}
	return s.sys.Chown(path, uid, gid)
}

func (s *Store) remove(name string) error {
	if s.ro {
		return errors.New("relay: the data directory was opened read-only")
	}
	err := os.Remove(s.path(name))
	// On Windows a file that another program has open (a virus scanner, an
	// indexer, a reader of ours) cannot be deleted until it lets go: the error is
	// a sharing violation, which is not an ErrPermission, so any error is tried
	// again for a short while.
	for i := 0; err != nil && !errors.Is(err, fs.ErrNotExist) && runtime.GOOS == "windows" && i < 40; i++ {
		time.Sleep(25 * time.Millisecond)
		err = os.Remove(s.path(name))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		return s.sys.SyncDir(s.dir) // the removal must survive a power loss too
	}
	return nil
}

// readFile reads a state file with a size bound. ok is false for a file that
// does not exist.
func (s *Store) readFile(name string) (b []byte, ok bool, err error) {
	p := s.path(name)
	f, err := os.Open(p)
	// On Windows a file is for a moment closed to everyone while another program
	// has it open without sharing, or while a new version is renamed over it (the
	// error is a sharing violation or access denied). That is not a file that
	// cannot be read.
	for i := 0; err != nil && !errors.Is(err, fs.ErrNotExist) && runtime.GOOS == "windows" && i < 40; i++ {
		time.Sleep(25 * time.Millisecond)
		f, err = os.Open(p)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if !s.ro {
		if err := tighten(p, 0o600); err != nil {
			return nil, false, err
		}
	}
	b, err = io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, false, err
	}
	if len(b) > maxFileSize {
		return nil, false, fmt.Errorf("%w: %s is too large", ErrCorrupt, name)
	}
	return b, true, nil
}

func (s *Store) readJSON(name string, v any) (ok bool, err error) {
	b, ok, err := s.readFile(name)
	if err != nil || !ok {
		return false, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false, fmt.Errorf("%w: %s: %v", ErrCorrupt, name, err)
	}
	if dec.More() {
		return false, fmt.Errorf("%w: %s: trailing data", ErrCorrupt, name)
	}
	return true, nil
}

func hexN(s string, n int) ([]byte, bool) {
	b, err := hex.DecodeString(s)
	return b, err == nil && len(b) == n
}

func hexRange(s string, lo, hi int) ([]byte, bool) {
	b, err := hex.DecodeString(s)
	return b, err == nil && len(b) >= lo && len(b) <= hi
}

// ----------------------------------------------------------------- key

type keyFile struct {
	Version int    `json:"version"`
	Private string `json:"private"`
}

// SaveKey stores the relay key (0600). It refuses to overwrite one.
func (s *Store) SaveKey(k proto.Keypair) error {
	if _, err := os.Stat(s.path(KeyFile)); err == nil {
		return errors.New("relay: a relay key exists already")
	}
	return s.write(KeyFile, keyFile{Version: formatNumber, Private: hex.EncodeToString(k.Private[:])})
}

// LoadKey reads the relay key.
func (s *Store) LoadKey() (proto.Keypair, error) { return s.loadKeyFile(KeyFile) }

func (s *Store) loadKeyFile(name string) (proto.Keypair, error) {
	var f keyFile
	ok, err := s.readJSON(name, &f)
	if err != nil {
		return proto.Keypair{}, err
	}
	if !ok {
		return proto.Keypair{}, ErrNotInitialized
	}
	b, good := hexN(f.Private, 32)
	if f.Version != formatNumber || !good {
		return proto.Keypair{}, fmt.Errorf("%w: %s", ErrCorrupt, name)
	}
	var priv [32]byte
	copy(priv[:], b)
	kp, err := proto.KeypairFromPrivate(priv)
	if err != nil || kp.Public == ([32]byte{}) {
		return proto.Keypair{}, fmt.Errorf("%w: %s", ErrCorrupt, name)
	}
	return kp, nil
}

// ---------------------------------------------------------------- config

// Config is what `init` saves about the relay's public address.
type Config struct {
	Version int      `json:"version"`
	Port    int      `json:"port"`
	Public  []string `json:"public"` // ip:port candidates
	Address string   `json:"address"`
}

// SaveConfig stores the config.
func (s *Store) SaveConfig(c Config) error { c.Version = formatNumber; return s.write(ConfigFile, c) }

// LoadConfig reads the config and checks that its address matches the key.
func (s *Store) LoadConfig(key [32]byte) (Config, error) {
	var c Config
	ok, err := s.readJSON(ConfigFile, &c)
	if err != nil {
		return c, err
	}
	if !ok {
		return c, fmt.Errorf("%w: %s is missing", ErrCorrupt, ConfigFile)
	}
	a, err := relaywire.DecodeAddress(c.Address)
	if c.Version != formatNumber || c.Port < 1 || c.Port > 65535 || err != nil || a.Key != key {
		return c, fmt.Errorf("%w: %s", ErrCorrupt, ConfigFile)
	}
	return c, nil
}

// ----------------------------------------------------------------- owner

type ownerFile struct {
	Version int    `json:"version"`
	X25519  string `json:"x25519"`
	Ed25519 string `json:"ed25519"`
	Room    string `json:"room"`
	Claimed string `json:"claimed"`
}

// SaveOwner implements server.RelayStore. It is a claim: no room that is left
// from before may come with it.
func (s *Store) SaveOwner(o server.OwnerRecord) error {
	if err := s.removeAllRooms(); err != nil {
		return err
	}
	return s.write(OwnerFile, ownerFile{Version: formatNumber, X25519: hex.EncodeToString(o.X25519[:]),
		Ed25519: hex.EncodeToString(o.Ed25519[:]), Room: hex.EncodeToString(o.Room[:]), Claimed: o.Claimed.UTC().Format(time.RFC3339)})
}

// LoadOwner reads the owner (nil: unclaimed).
func (s *Store) LoadOwner() (*server.OwnerRecord, error) {
	var f ownerFile
	ok, err := s.readJSON(OwnerFile, &f)
	if err != nil || !ok {
		return nil, err
	}
	x, ok1 := hexN(f.X25519, 32)
	e, ok2 := hexN(f.Ed25519, 32)
	r, ok3 := hexN(f.Room, 8)
	t, terr := time.Parse(time.RFC3339, f.Claimed)
	if f.Version != formatNumber || !ok1 || !ok2 || !ok3 || terr != nil {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, OwnerFile)
	}
	o := &server.OwnerRecord{Claimed: t}
	copy(o.X25519[:], x)
	copy(o.Ed25519[:], e)
	copy(o.Room[:], r)
	if o.X25519 == ([32]byte{}) || o.Ed25519 == ([32]byte{}) || o.Room == ([8]byte{}) {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, OwnerFile)
	}
	return o, nil
}

// ----------------------------------------------------------------- claim

type claimFile struct {
	Version   int    `json:"version"`
	PSK       string `json:"psk"`
	ProofHash string `json:"proofHash"`
	Created   string `json:"created"`
	Expires   string `json:"expires"`
	Reset     bool   `json:"reset,omitempty"`
}

// SaveClaim implements server.RelayStore (nil removes the claim).
func (s *Store) SaveClaim(c *server.ClaimRecord) error {
	if c == nil {
		return s.remove(ClaimFile)
	}
	return s.write(ClaimFile, claimFile{Version: formatNumber, PSK: hex.EncodeToString(c.PSK[:]),
		ProofHash: hex.EncodeToString(c.ProofHash[:]), Created: c.Created.UTC().Format(time.RFC3339),
		Expires: c.Expires.UTC().Format(time.RFC3339), Reset: c.Reset})
}

// LoadClaim reads the pending claim (nil: none).
func (s *Store) LoadClaim() (*server.ClaimRecord, error) {
	var f claimFile
	ok, err := s.readJSON(ClaimFile, &f)
	if err != nil || !ok {
		return nil, err
	}
	p, ok1 := hexN(f.PSK, 32)
	h, ok2 := hexN(f.ProofHash, 32)
	cr, e1 := time.Parse(time.RFC3339, f.Created)
	ex, e2 := time.Parse(time.RFC3339, f.Expires)
	if f.Version != formatNumber || !ok1 || !ok2 || e1 != nil || e2 != nil {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, ClaimFile)
	}
	c := &server.ClaimRecord{Created: cr, Expires: ex, Reset: f.Reset}
	copy(c.PSK[:], p)
	copy(c.ProofHash[:], h)
	return c, nil
}

// NewClaim makes a fresh claim code and its record. The code is shown once and
// not stored.
func NewClaim(now time.Time, reset bool) (code string, rec *server.ClaimRecord, err error) {
	code, err = relaywire.NewClaimCode()
	if err != nil {
		return "", nil, err
	}
	psk, proof, err := relaywire.ClaimSecrets(code)
	if err != nil {
		return "", nil, err
	}
	return code, &server.ClaimRecord{PSK: psk, ProofHash: relaywire.ProofHash(proof), Created: now, Expires: now.Add(ClaimTTL), Reset: reset}, nil
}

// -------------------------------------------------------------- documents

// SaveRegistry implements server.RelayStore.
func (s *Store) SaveRegistry(b []byte) error { return s.writeFile(RegistryFile, b, true) }

// SaveRules implements server.RelayStore.
func (s *Store) SaveRules(b []byte) error { return s.writeFile(RulesFile, b, true) }

func (s *Store) loadDoc(name string, max int) ([]byte, error) {
	b, ok, err := s.readFile(name)
	if err != nil || !ok {
		return nil, err
	}
	if len(b) == 0 || len(b) > max {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, name)
	}
	return b, nil
}

// ---------------------------------------------------------------- invites

type inviteFile struct {
	Version int            `json:"version"`
	Invites []inviteRecord `json:"invites"`
}

type inviteRecord struct {
	Secret   string `json:"secret"`
	Created  string `json:"created"`
	Expires  string `json:"expires"`
	Uses     int    `json:"uses"`
	UsesLeft int    `json:"usesLeft"`
}

// SaveInvites implements server.RelayStore.
func (s *Store) SaveInvites(list []invite.Secret) error {
	f := inviteFile{Version: formatNumber, Invites: []inviteRecord{}}
	for _, in := range list {
		f.Invites = append(f.Invites, inviteRecord{Secret: hex.EncodeToString(in.Secret[:]),
			Created: in.Created.UTC().Format(time.RFC3339), Expires: in.Expires.UTC().Format(time.RFC3339), Uses: in.Uses, UsesLeft: in.UsesLeft})
	}
	return s.write(InvitesFile, f)
}

// LoadInvites reads the saved invites.
func (s *Store) LoadInvites() ([]invite.Secret, error) {
	var f inviteFile
	ok, err := s.readJSON(InvitesFile, &f)
	if err != nil || !ok {
		return nil, err
	}
	if f.Version != formatNumber || len(f.Invites) > invite.MaxActive {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, InvitesFile)
	}
	out := make([]invite.Secret, 0, len(f.Invites))
	for _, r := range f.Invites {
		sb, ok := hexN(r.Secret, 32)
		c, e1 := time.Parse(time.RFC3339, r.Created)
		x, e2 := time.Parse(time.RFC3339, r.Expires)
		if !ok || e1 != nil || e2 != nil {
			return nil, fmt.Errorf("%w: %s", ErrCorrupt, InvitesFile)
		}
		in := invite.Secret{Created: c, Expires: x, Uses: r.Uses, UsesLeft: r.UsesLeft}
		copy(in.Secret[:], sb)
		out = append(out, in)
	}
	return out, nil
}

// ----------------------------------------------------------------- passes

type passFile struct {
	Version int      `json:"version"`
	Active  []string `json:"active"`
	Ended   []string `json:"ended"`
}

// SavePasses implements server.RelayStore.
func (s *Store) SavePasses(p server.PassState) error {
	f := passFile{Version: formatNumber, Active: []string{}, Ended: []string{}}
	for _, a := range p.Active {
		f.Active = append(f.Active, hex.EncodeToString(a))
	}
	for _, e := range p.Ended {
		f.Ended = append(f.Ended, hex.EncodeToString(e[:]))
	}
	return s.write(PassesFile, f)
}

// LoadPasses reads the saved guest passes.
func (s *Store) LoadPasses() (server.PassState, error) {
	var f passFile
	var out server.PassState
	ok, err := s.readJSON(PassesFile, &f)
	if err != nil || !ok {
		return out, err
	}
	if f.Version != formatNumber || len(f.Active) > server.MaxGuestPasses || len(f.Ended) > e2e.MaxEndedPasses {
		return out, fmt.Errorf("%w: %s", ErrCorrupt, PassesFile)
	}
	for _, a := range f.Active {
		b, good := hexRange(a, e2e.MinSignedGuestPassLen, e2e.MaxSignedGuestPassLen)
		if !good {
			return out, fmt.Errorf("%w: %s", ErrCorrupt, PassesFile)
		}
		out.Active = append(out.Active, b)
	}
	for _, e := range f.Ended {
		b, good := hexN(e, 8)
		if !good {
			return out, fmt.Errorf("%w: %s", ErrCorrupt, PassesFile)
		}
		var id [8]byte
		copy(id[:], b)
		out.Ended = append(out.Ended, id)
	}
	return out, nil
}

// ClearOwnerState implements server.RelayStore: it removes everything that
// belongs to an owner, every further room first and the owner file last (so an
// interrupted clean-up is finished by the next start, see Load).
func (s *Store) ClearOwnerState() error {
	if err := s.removeAllRooms(); err != nil {
		return err
	}
	for _, n := range []string{RegistryFile, RulesFile, InvitesFile, PassesFile, OwnerFile} {
		if err := s.remove(n); err != nil {
			return err
		}
	}
	return nil
}

// ------------------------------------------------------------------- load

// StaleReset reports whether a claim record that carries the reset flag is older
// than the owner's claim: the reset it records was applied before this owner
// claimed (a reset that is still to be applied is made after the owner's claim).
// Both times are kept to the second.
func StaleReset(c *server.ClaimRecord, o *server.OwnerRecord) bool {
	return c.Created.Before(o.Claimed.Truncate(time.Second))
}

// State is everything a relay loads at start.
type State struct {
	Key      proto.Keypair
	Config   Config
	Address  *relaywire.Address
	Owner    *server.OwnerRecord
	Claim    *server.ClaimRecord
	Registry []byte
	Rules    []byte
	Invites  []invite.Secret
	Passes   server.PassState
	// Rooms are the rooms besides the first, which the fields above belong to;
	// Retired the IDs of rooms that were deleted.
	Rooms   []*RoomState
	Retired [][8]byte
}

// Load reads and checks the whole directory. Any damaged or inconsistent file
// is an error wrapping ErrCorrupt; nothing is ever repaired or reset here,
// except the completion of a reset-owner or of a room's creation or deletion
// that was interrupted, and the removal of a claim record that is out of date.
func (s *Store) Load() (*State, error) { return s.load(!s.ro) }

// LoadReadOnly is Load that changes nothing on disk (the status command): it
// shows the state as Load would leave it.
func (s *Store) LoadReadOnly() (*State, error) { return s.load(false) }

func (s *Store) load(repair bool) (*State, error) {
	k, err := s.LoadKey()
	if err != nil {
		return nil, err
	}
	cfg, err := s.LoadConfig(k.Public)
	if err != nil {
		return nil, err
	}
	addr, _ := relaywire.DecodeAddress(cfg.Address)
	st := &State{Key: k, Config: cfg, Address: addr}
	if st.Claim, err = s.LoadClaim(); err != nil {
		return nil, err
	}
	if st.Owner, err = s.LoadOwner(); err != nil {
		return nil, err
	}
	skipOwnerState := false
	if st.Claim != nil && st.Claim.Reset && st.Owner != nil {
		if StaleReset(st.Claim, st.Owner) {
			// The owner claimed after this reset was made: the record is what is left of
			// a reset that has long been applied, and must not wipe the owner who
			// claimed since.
			st.Claim = nil
			if repair {
				_ = s.SaveClaim(nil)
			}
		} else {
			// reset-owner was interrupted after it wrote the new claim: finish it.
			if repair {
				if err := s.ClearOwnerState(); err != nil {
					return nil, err
				}
			}
			st.Owner = nil
			skipOwnerState = !repair // what a read-only look sees is the state after the reset
		}
	}
	if st.Owner != nil {
		st.Claim = nil // a claim file left behind by an interrupted claim
		if repair {
			_ = s.SaveClaim(nil)
		}
	}
	// A reset that left no owner also leaves no room, whatever is still on disk.
	resetDone := st.Claim != nil && st.Claim.Reset && st.Owner == nil
	if resetDone && repair {
		if err := s.removeAllRooms(); err != nil {
			return nil, err
		}
		// The reset is done: the flag has nothing left to say, and would only wait
		// for the next owner's claim to be mistaken for an interrupted reset.
		st.Claim.Reset = false
		if err := s.SaveClaim(st.Claim); err != nil {
			return nil, err
		}
	}
	if !skipOwnerState {
		var room [8]byte
		if st.Owner != nil {
			room = st.Owner.Room
		}
		if st.Registry, st.Rules, st.Invites, st.Passes, err = s.loadDocs(st.Owner, room); err != nil {
			return nil, err
		}
	}
	if st.Owner == nil && (st.Registry != nil || st.Rules != nil || len(st.Invites) > 0 || len(st.Passes.Active) > 0) {
		return nil, fmt.Errorf("%w: owner state without an owner (run `reset-owner` to start over)", ErrCorrupt)
	}
	if st.Retired, err = s.loadRetired(); err != nil {
		return nil, err
	}
	if !skipOwnerState && !resetDone {
		if err := s.loadRooms(st, repair); err != nil {
			return nil, err
		}
	}
	return st, nil
}
