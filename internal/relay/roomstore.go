package relay

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/server"
)

// Rooms other than the first one (docs/14, 14.4). Each has a directory of its
// own under RoomsDir, named at random (the name says nothing about the room),
// with the files of a room. A directory appears and disappears by a rename, so a
// crash leaves a whole room, or a leftover that the next start removes.
const (
	RoomsDir    = "rooms"
	RoomKeyFile = "room.key"  // the room's X25519 private key
	RoomFile    = "room.json" // the room ID, capacity and owner
	// RetiredFile lists the IDs of deleted rooms: documents signed for one must
	// never fit a new room.
	RetiredFile = "retired.json"

	newSuffix     = ".new"     // a room that is being created
	deletedSuffix = ".deleted" // a room that is being erased
	roomNameLen   = 32         // hex digits
	maxRetired    = 10000
)

// Bounds of --max-rooms, the first room included.
const (
	DefaultMaxRooms = 8
	// MaxRoomsLimit also bounds the hashes an Init costs (one per room).
	MaxRoomsLimit = 32
)

// RoomState is what a relay loads of one room besides the first.
type RoomState struct {
	name       string // its directory under RoomsDir
	Key        proto.Keypair
	ID         [8]byte
	MaxMembers int
	Registry   []byte
	Rules      []byte
	Invites    []invite.Secret
	Passes     server.PassState
}

type roomFile struct {
	Version    int    `json:"version"`
	Room       string `json:"room"`
	MaxMembers int    `json:"maxMembers"`
	// Owner is a hash of the owner's public keys. A relay of an older version
	// forgets an owner without knowing about rooms; this keeps the next owner
	// from getting them.
	Owner string `json:"owner"`
}

type retiredFile struct {
	Version int      `json:"version"`
	Rooms   []string `json:"rooms"`
}

func ownerTag(o *server.OwnerRecord) string {
	h := sha256.New()
	h.Write([]byte("squadvoice room owner"))
	h.Write(o.X25519[:])
	h.Write(o.Ed25519[:])
	return hex.EncodeToString(h.Sum(nil))
}

func isRoomName(s string) bool {
	return len(s) == roomNameLen && strings.Trim(s, "0123456789abcdef") == ""
}

// sub is the store of a directory below this one.
func (s *Store) sub(dir string) *Store { return &Store{dir: dir, sys: s.sys, ro: s.ro} }

func (s *Store) roomDir(name string) string { return filepath.Join(s.dir, RoomsDir, name) }

func (s *Store) mkdir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return s.handOver(path)
}

// createRoom writes a new room's directory: complete under a temporary name
// first, then renamed to its own.
func (s *Store) createRoom(owner *server.OwnerRecord, key proto.Keypair, id [8]byte, maxMembers int) (name string, err error) {
	if s.ro {
		return "", errors.New("relay: the data directory was opened read-only")
	}
	if err := s.mkdir(s.path(RoomsDir)); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if err := s.sys.SyncDir(s.dir); err != nil {
		return "", err
	}
	var b [roomNameLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	name = hex.EncodeToString(b[:])
	tmp := s.roomDir(name + newSuffix)
	if err := s.mkdir(tmp); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
	rs := s.sub(tmp)
	if err := rs.write(RoomKeyFile, keyFile{Version: formatNumber, Private: hex.EncodeToString(key.Private[:])}); err != nil {
		return "", err
	}
	if err := rs.write(RoomFile, roomFile{Version: formatNumber, Room: hex.EncodeToString(id[:]), MaxMembers: maxMembers, Owner: ownerTag(owner)}); err != nil {
		return "", err
	}
	if err := replaceFile(tmp, s.roomDir(name)); err != nil {
		return "", err
	}
	if err := s.sys.SyncDir(s.path(RoomsDir)); err != nil {
		os.RemoveAll(s.roomDir(name))
		return "", err
	}
	return name, nil
}

// unlinkRoom is the moment a room stops existing: its directory gets the name of
// one that is to be erased. eraseRoom (or the next start) does the rest. gone
// says that the room no longer exists; with an error, that a power failure could
// still bring its directory back.
func (s *Store) unlinkRoom(name string) (gone bool, err error) {
	if s.ro {
		return false, errors.New("relay: the data directory was opened read-only")
	}
	if err := replaceFile(s.roomDir(name), s.roomDir(name+deletedSuffix)); err != nil {
		return false, err
	}
	return true, s.sys.SyncDir(s.path(RoomsDir))
}

func (s *Store) eraseRoom(name string) error {
	if err := os.RemoveAll(s.roomDir(name + deletedSuffix)); err != nil {
		return err
	}
	return s.sys.SyncDir(s.path(RoomsDir))
}

// removeAllRooms removes every room without reading any, so that it also works
// on damaged ones.
func (s *Store) removeAllRooms() error {
	if s.ro {
		return errors.New("relay: the data directory was opened read-only")
	}
	root := s.path(RoomsDir)
	fi, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.IsDir() {
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			// Renamed first: a room must not be left half erased under its own name.
			if isRoomName(name) && e.IsDir() {
				if _, err := s.unlinkRoom(name); err != nil {
					return err
				}
				name += deletedSuffix
			}
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	return s.sys.SyncDir(s.dir)
}

func (s *Store) loadRetired() ([][8]byte, error) {
	var f retiredFile
	ok, err := s.readJSON(RetiredFile, &f)
	if err != nil || !ok {
		return nil, err
	}
	if f.Version != formatNumber || len(f.Rooms) > maxRetired {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, RetiredFile)
	}
	out := make([][8]byte, len(f.Rooms))
	for i, r := range f.Rooms {
		b, good := hexN(r, 8)
		if !good {
			return nil, fmt.Errorf("%w: %s", ErrCorrupt, RetiredFile)
		}
		copy(out[i][:], b)
	}
	return out, nil
}

func (s *Store) saveRetired(ids [][8]byte) error {
	f := retiredFile{Version: formatNumber, Rooms: make([]string, len(ids))}
	for i, id := range ids {
		f.Rooms[i] = hex.EncodeToString(id[:])
	}
	return s.write(RetiredFile, f)
}

// loadDocs reads what an owner put in the room of this directory and verifies
// the signed documents under the owner's key and the room's ID.
func (s *Store) loadDocs(owner *server.OwnerRecord, room [8]byte) (registry, rules []byte, invites []invite.Secret, passes server.PassState, err error) {
	if registry, err = s.loadDoc(RegistryFile, e2e.MaxSignedRegistry); err != nil {
		return
	}
	if rules, err = s.loadDoc(RulesFile, e2e.SignedRulesLen); err != nil {
		return
	}
	if invites, err = s.LoadInvites(); err != nil {
		return
	}
	if passes, err = s.LoadPasses(); err != nil {
		return
	}
	if owner == nil {
		return
	}
	// Verify the documents now so the error names the file.
	oid := OwnerIdentity(owner)
	if registry != nil {
		if r, perr := e2e.ParseSignedRegistry(registry, oid); perr != nil || r.Room != e2e.RoomID(room) {
			err = fmt.Errorf("%w: %s does not verify under the owner key", ErrCorrupt, RegistryFile)
			return
		}
	}
	if rules != nil {
		if r, perr := e2e.ParseSignedRules(rules, oid); perr != nil || r.Room != e2e.RoomID(room) {
			err = fmt.Errorf("%w: %s does not verify under the owner key", ErrCorrupt, RulesFile)
		}
	}
	return
}

// loadRooms reads and checks every room besides the first. st already holds the
// relay key and the owner. With repair it removes what an interrupted creation
// or deletion left, but only once every room has been found whole.
func (s *Store) loadRooms(st *State, repair bool) error {
	root := s.path(RoomsDir)
	fi, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrCorrupt, RoomsDir)
	}
	if !s.ro {
		if err := tighten(root, 0o700); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var names, leftovers, retired []string
	for _, e := range entries {
		name := e.Name()
		stem, isNew := strings.CutSuffix(name, newSuffix)
		if !isNew {
			stem, _ = strings.CutSuffix(name, deletedSuffix)
		}
		switch {
		case !e.IsDir() || !isRoomName(stem):
			return fmt.Errorf("%w: unexpected entry %q in %s", ErrCorrupt, name, RoomsDir)
		case stem != name:
			leftovers = append(leftovers, name)
		default:
			names = append(names, name)
		}
	}
	if len(names) > MaxRoomsLimit-1 {
		return fmt.Errorf("%w: more than %d rooms", ErrCorrupt, MaxRoomsLimit)
	}
	if len(names) > 0 && st.Owner == nil {
		return fmt.Errorf("%w: rooms without an owner (run `reset-owner` to start over)", ErrCorrupt)
	}
	keys := map[[32]byte]bool{st.Key.Public: true}
	ids := map[[8]byte]bool{}
	if st.Owner != nil {
		ids[st.Owner.Room] = true
	}
	for _, name := range names {
		room, err := s.sub(s.roomDir(name)).loadRoom(st.Owner)
		if err != nil {
			return fmt.Errorf("room directory %s/%s: %w", RoomsDir, name, err)
		}
		if keys[room.Key.Public] || ids[room.ID] {
			return fmt.Errorf("%w: room directory %s/%s has the key or ID of another room", ErrCorrupt, RoomsDir, name)
		}
		keys[room.Key.Public], ids[room.ID] = true, true
		if slices.Contains(st.Retired, room.ID) {
			// Its deletion was interrupted right after the ID was retired.
			retired = append(retired, name)
			continue
		}
		room.name = name
		st.Rooms = append(st.Rooms, room)
	}
	if repair {
		for _, name := range retired {
			if _, err := s.unlinkRoom(name); err != nil {
				return err
			}
			leftovers = append(leftovers, name+deletedSuffix)
		}
		for _, name := range leftovers {
			if err := os.RemoveAll(s.roomDir(name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// loadRoom reads the room in this directory. The key and the room file are there
// from the moment the directory is: without them it is damaged.
func (s *Store) loadRoom(owner *server.OwnerRecord) (*RoomState, error) {
	if !s.ro {
		if err := tighten(s.dir, 0o700); err != nil {
			return nil, err
		}
	}
	room := &RoomState{}
	var err error
	if room.Key, err = s.loadKeyFile(RoomKeyFile); errors.Is(err, ErrNotInitialized) {
		return nil, fmt.Errorf("%w: %s is missing", ErrCorrupt, RoomKeyFile)
	} else if err != nil {
		return nil, err
	}
	var f roomFile
	ok, err := s.readJSON(RoomFile, &f)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s is missing", ErrCorrupt, RoomFile)
	}
	id, good := hexN(f.Room, 8)
	if f.Version != formatNumber || !good || f.MaxMembers < 2 || f.MaxMembers > server.MaxUsers {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, RoomFile)
	}
	copy(room.ID[:], id)
	if room.ID == ([8]byte{}) {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, RoomFile)
	}
	if owner == nil || f.Owner != ownerTag(owner) {
		return nil, fmt.Errorf("%w: the room belongs to another owner", ErrCorrupt)
	}
	room.MaxMembers = f.MaxMembers
	room.Registry, room.Rules, room.Invites, room.Passes, err = s.loadDocs(owner, room.ID)
	if err != nil {
		return nil, err
	}
	return room, nil
}

// roomStore is the server.RelayStore of a room besides the first: it keeps the
// documents. The owner and the claim code are the first room's alone.
type roomStore struct{ *Store }

// The room's server logs what these return, and a log names no room (I7).

func (s roomStore) SaveRegistry(b []byte) error { return pathless(s.Store.SaveRegistry(b)) }
func (s roomStore) SaveRules(b []byte) error    { return pathless(s.Store.SaveRules(b)) }
func (s roomStore) SaveInvites(l []invite.Secret) error {
	return pathless(s.Store.SaveInvites(l))
}
func (s roomStore) SavePasses(p server.PassState) error { return pathless(s.Store.SavePasses(p)) }

func pathless(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(cause(err))
}

var errNotFirstRoom = errors.New("relay: only the first room keeps the owner")

func (roomStore) SaveOwner(server.OwnerRecord) error  { return errNotFirstRoom }
func (roomStore) SaveClaim(*server.ClaimRecord) error { return errNotFirstRoom }
func (roomStore) ClearOwnerState() error              { return errNotFirstRoom }
