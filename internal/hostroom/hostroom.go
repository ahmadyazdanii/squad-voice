// Package hostroom owns what a host keeps of each room it hosts (docs/14, 14.6):
// the remembered members, the room's ID and counters, the signed documents and
// guest passes, and the share, music and video policies. A Room is bound to one
// directory, so whoever holds one cannot reach another room's state.
//
// The first room (the one in DataDir/room.json) keeps its files in the data
// directory and its policies in the settings, as versions before 2.2 wrote them.
// Every further room has DataDir/rooms/<room ID in hex>/ with the same files and
// policies.json. Such a directory appears and disappears by a rename, and a file
// in it that cannot be used is an error of that room, never an empty state.
package hostroom

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/members"
	"squadvoice/internal/roomstate"
)

// Names in the data directory.
const (
	RoomsDir     = "rooms"
	MembersFile  = "members.json"
	StateFile    = "room.json"
	PoliciesFile = "policies.json"

	newSuffix     = ".new"     // a room that is being created
	deletedSuffix = ".deleted" // a room that is being erased
)

// Errors, with the text the UI shows.
var (
	ErrMembersDamaged = errors.New("The remembered-members file is damaged. Move members.json away and try again.")
	ErrStateDamaged   = errors.New("The room file (room.json) is damaged. Move it away and try again.")
	ErrNoRoom         = errors.New("The files of this room are missing.")
	ErrExists         = errors.New("That room exists already.")
)

// DamagedError is a file of a further room that cannot be used.
type DamagedError struct {
	Room e2e.RoomID
	File string
}

func (e *DamagedError) Error() string {
	return fmt.Sprintf("The files of this room are damaged (%s/%s/%s). Move that folder away and try again.",
		RoomsDir, hex.EncodeToString(e.Room[:]), e.File)
}

// Policies are what the host allows in one room.
type Policies struct {
	Share, Music   config.SharePolicy
	VideoLimitKbps int // 0 = automatic
}

// DefaultPolicies are the policies of a new room.
func DefaultPolicies() Policies {
	d := config.Default()
	return Policies{Share: d.SharePolicy, Music: d.MusicPolicy, VideoLimitKbps: d.ShareUploadLimitKbps}
}

func validPolicy(p config.SharePolicy) bool {
	return p == config.PolicyEveryone || p == config.PolicyHost || p == config.PolicyNobody
}

func (p Policies) valid() bool {
	return validPolicy(p.Share) && validPolicy(p.Music) && slices.Contains(config.ShareUploadLimits, p.VideoLimitKbps)
}

// clean replaces what is not allowed with the default, as the settings do.
func (p *Policies) clean() {
	if !validPolicy(p.Share) {
		p.Share = config.PolicyEveryone
	}
	if !validPolicy(p.Music) {
		p.Music = config.PolicyEveryone
	}
	if !slices.Contains(config.ShareUploadLimits, p.VideoLimitKbps) {
		p.VideoLimitKbps = 0
	}
}

type policyStore interface {
	get() Policies
	update(f func(*Policies)) error
}

// Room is the stored state of one room. It is safe for concurrent use.
type Room struct {
	dir     string // empty: memory only
	strict  bool   // a further room
	members *members.Store
	state   *roomstate.State
	pol     policyStore

	undoMu sync.Mutex
	undos  []Undo // only when the room lives in memory
}

// ID returns the room ID.
func (r *Room) ID() e2e.RoomID { return r.state.Room() }

// Members returns the remembered members of this room.
func (r *Room) Members() *members.Store { return r.members }

// State returns the room's ID and counters.
func (r *Room) State() *roomstate.State { return r.state }

// Policies returns the room's policies.
func (r *Room) Policies() Policies { return r.pol.get() }

// SetPolicies changes the room's policies. A change applies at once; the error
// says that it could not be saved.
func (r *Room) SetPolicies(f func(*Policies)) error { return r.pol.update(f) }

// OpenDocs loads the signed registry, rules and guest passes of this room.
func (r *Room) OpenDocs(owner e2e.PublicIdentity, sign ed25519.PrivateKey) (*hostdocs.Docs, error) {
	if !r.strict {
		return hostdocs.Open(r.dir, r.ID(), owner, sign, r.state)
	}
	d, err := hostdocs.OpenStrict(r.dir, r.ID(), owner, sign, r.state)
	var bad *hostdocs.DamagedError
	if errors.As(err, &bad) {
		return nil, &DamagedError{Room: r.ID(), File: bad.File}
	}
	return d, err
}

// Rooms hands out the rooms of one data directory, one Room for each, so that
// no two objects ever write the same files. It is safe for concurrent use.
type Rooms struct {
	dir      string
	settings *config.Store

	mu      sync.Mutex
	first   *Room
	further map[e2e.RoomID]*Room
}

// New returns the rooms of dataDir (empty: the first room in memory only, and no
// further rooms). settings holds the policies of the first room.
func New(dataDir string, settings *config.Store) *Rooms {
	return &Rooms{dir: dataDir, settings: settings, further: map[e2e.RoomID]*Room{}}
}

// First returns the first room, making its ID if the data directory has none.
// An error is not remembered: the next call reads the files again.
func (s *Rooms) First() (*Room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.first != nil {
		return s.first, nil
	}
	path := ""
	if s.dir != "" {
		path = filepath.Join(s.dir, MembersFile)
	}
	m, err := members.Open(path)
	if err != nil {
		return nil, ErrMembersDamaged
	}
	st, err := roomstate.Open(s.dir)
	if err != nil {
		return nil, ErrStateDamaged
	}
	s.first = &Room{dir: s.dir, members: m, state: st, pol: settingsPolicies{s.settings}}
	return s.first, nil
}

// SetFirstPolicies changes the policies of the first room. It reads none of the
// room's files, so it works whatever state they are in.
func (s *Rooms) SetFirstPolicies(f func(*Policies)) { _ = settingsPolicies{s.settings}.update(f) }

func (s *Rooms) path(room e2e.RoomID) string {
	return filepath.Join(s.dir, RoomsDir, hex.EncodeToString(room[:]))
}

// Further returns a further room.
func (s *Rooms) Further(room e2e.RoomID) (*Room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.further[room]; r != nil {
		return r, nil
	}
	if s.dir == "" || room == (e2e.RoomID{}) {
		return nil, ErrNoRoom
	}
	dir := s.path(room)
	if fi, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoRoom
	} else if err != nil || !fi.IsDir() {
		return nil, &DamagedError{Room: room, File: "."}
	}
	damaged := func(file string) (*Room, error) { return nil, &DamagedError{Room: room, File: file} }
	st, err := roomstate.Load(dir)
	if err != nil || st.Room() != room {
		return damaged(StateFile)
	}
	m, err := members.OpenExisting(filepath.Join(dir, MembersFile))
	if err != nil {
		return damaged(MembersFile)
	}
	pol, err := openPolicies(filepath.Join(dir, PoliciesFile))
	if err != nil {
		return damaged(PoliciesFile)
	}
	r := &Room{dir: dir, strict: true, members: m, state: st, pol: pol}
	s.further[room] = r
	return r, nil
}

// Create makes the directory of a further room: complete under a temporary name
// first, then renamed to its own.
func (s *Rooms) Create(room e2e.RoomID, pol Policies) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" || room == (e2e.RoomID{}) || !pol.valid() {
		return errors.New("hostroom: invalid room")
	}
	if st, err := roomstate.Load(s.dir); err == nil && st.Room() == room {
		return ErrExists
	}
	dir := s.path(room)
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return ErrExists
	}
	root := filepath.Join(s.dir, RoomsDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	tmp := dir + newSuffix
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
	if err := members.Create(filepath.Join(tmp, MembersFile)); err != nil {
		return err
	}
	if err := roomstate.Create(tmp, room); err != nil {
		return err
	}
	if err := writePolicies(filepath.Join(tmp, PoliciesFile), pol); err != nil {
		return err
	}
	if err := atomicfile.SyncDir(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	if err := atomicfile.SyncDir(root); err != nil {
		return err
	}
	return atomicfile.SyncDir(s.dir)
}

// Delete removes a further room for good; a room that is not there is no error.
// The caller must not be hosting it. The rename is the moment the room is gone:
// Recover finishes an erasure that was interrupted after it.
func (s *Rooms) Delete(room e2e.RoomID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" || room == (e2e.RoomID{}) {
		return nil
	}
	delete(s.further, room)
	dir := s.path(room)
	gone := dir + deletedSuffix
	if _, err := os.Lstat(dir); err == nil {
		if err := os.RemoveAll(gone); err != nil {
			return err
		}
		if err := os.Rename(dir, gone); err != nil {
			return err
		}
		if err := atomicfile.SyncDir(filepath.Dir(dir)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.RemoveAll(gone)
}

// Recover removes what an interrupted creation or deletion left behind. It
// touches nothing else and is meant to run when the program starts.
func (s *Rooms) Recover() error {
	if s.dir == "" {
		return nil
	}
	root := filepath.Join(s.dir, RoomsDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		stem, left := strings.CutSuffix(name, newSuffix)
		if !left {
			stem, left = strings.CutSuffix(name, deletedSuffix)
		}
		if b, err := hex.DecodeString(stem); left && err == nil && len(b) == len(e2e.RoomID{}) {
			errs = append(errs, os.RemoveAll(filepath.Join(root, name)))
		}
	}
	return errors.Join(errs...)
}

// settingsPolicies keeps the first room's policies in the settings.
type settingsPolicies struct{ cfg *config.Store }

func (p settingsPolicies) get() Policies {
	s := p.cfg.Get()
	return Policies{Share: s.SharePolicy, Music: s.MusicPolicy, VideoLimitKbps: s.ShareUploadLimitKbps}
}

func (p settingsPolicies) update(f func(*Policies)) error {
	p.cfg.Update(func(s *config.Settings) {
		n := Policies{Share: s.SharePolicy, Music: s.MusicPolicy, VideoLimitKbps: s.ShareUploadLimitKbps}
		f(&n)
		s.SharePolicy, s.MusicPolicy, s.ShareUploadLimitKbps = n.Share, n.Music, n.VideoLimitKbps
	})
	return nil
}

// policiesFile is policies.json of a further room.
type policiesFile struct {
	Version        int                `json:"version"`
	Share          config.SharePolicy `json:"share"`
	Music          config.SharePolicy `json:"music"`
	VideoLimitKbps int                `json:"videoLimitKbps"`
}

type filePolicies struct {
	path string

	mu  sync.Mutex
	cur Policies
}

func openPolicies(path string) (*filePolicies, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	bad := errors.New("hostroom: damaged policies file")
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f policiesFile
	if len(data) > 4096 || dec.Decode(&f) != nil || f.Version != 1 {
		return nil, bad
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, bad
	}
	p := Policies{Share: f.Share, Music: f.Music, VideoLimitKbps: f.VideoLimitKbps}
	if !p.valid() {
		return nil, bad
	}
	return &filePolicies{path: path, cur: p}, nil
}

func writePolicies(path string, p Policies) error {
	data, err := json.Marshal(policiesFile{Version: 1, Share: p.Share, Music: p.Music, VideoLimitKbps: p.VideoLimitKbps})
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}

func (p *filePolicies) get() Policies {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cur
}

func (p *filePolicies) update(f func(*Policies)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.cur
	f(&n)
	n.clean()
	if n == p.cur {
		return nil
	}
	p.cur = n
	return writePolicies(p.path, n)
}
