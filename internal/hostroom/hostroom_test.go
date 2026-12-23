package hostroom

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
)

type owner struct {
	id   e2e.PublicIdentity
	sign ed25519.PrivateKey
}

func newOwner(t *testing.T) owner {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return owner{e2e.PublicIdentity{X25519: [32]byte{1}, Ed25519: pub}, priv}
}

var roomB, roomC = e2e.RoomID{0xb}, e2e.RoomID{0xc}

// files reads every file below dir.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func roomDir(dir string, id e2e.RoomID) string { return New(dir, nil).path(id) }

// populate writes every file a hosted room has.
func populate(t *testing.T, r *Room, o owner, name string) {
	t.Helper()
	if err := r.Members().AddIdentity(sha256.Sum256([]byte(name)), name, make([]byte, 32), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	d, err := r.OpenDocs(o.id, o.sign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpdateRegistry(r.Members().List()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpdateRules(hostdocs.Rules{Locked: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.IssuePass(e2e.PublicIdentity{X25519: [32]byte{9}, Ed25519: make([]byte, 32)}, "Guest"); err != nil {
		t.Fatal(err)
	}
}

func further(t *testing.T, s *Rooms, id e2e.RoomID) *Room {
	t.Helper()
	if err := s.Create(id, DefaultPolicies()); err != nil {
		t.Fatal(err)
	}
	r, err := s.Further(id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRoomsKeepSeparateState(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Open("")
	s := New(dir, cfg)
	first, err := s.First()
	if err != nil {
		t.Fatal(err)
	}
	o := newOwner(t)
	b, c := further(t, s, roomB), further(t, s, roomC)
	populate(t, b, o, "Bea")
	populate(t, c, o, "Cy")
	before := files(t, roomDir(dir, roomC))
	firstBefore := files(t, dir)

	populate(t, b, o, "Ben")
	if err := b.SetPolicies(func(p *Policies) {
		p.Share, p.Music, p.VideoLimitKbps = config.PolicyNobody, config.PolicyHost, 6000
	}); err != nil {
		t.Fatal(err)
	}
	after := files(t, dir)
	for name, content := range files(t, roomDir(dir, roomC)) {
		if before[name] != content {
			t.Errorf("room C changed: %s", name)
		}
	}
	for _, name := range []string{MembersFile, StateFile} {
		if after[name] != firstBefore[name] {
			t.Errorf("the first room changed: %s", name)
		}
	}
	if c.Policies() != DefaultPolicies() || first.Policies() != DefaultPolicies() {
		t.Fatalf("policies leaked: C %+v first %+v", c.Policies(), first.Policies())
	}
	if len(first.Members().List()) != 0 || len(c.Members().List()) != 1 || len(b.Members().List()) != 2 {
		t.Fatal("members leaked")
	}
	// The policies of B survive a restart; C's and the settings are what they were.
	s2 := New(dir, cfg)
	b2, err := s2.Further(roomB)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Policies{config.PolicyNobody, config.PolicyHost, 6000}); b2.Policies() != want {
		t.Fatalf("B's policies: %+v", b2.Policies())
	}
	if st := cfg.Get(); st.SharePolicy != config.PolicyEveryone {
		t.Fatal("the settings changed")
	}
}

func TestFirstRoomKeepsItsFilesAndItsPoliciesInTheSettings(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Open("")
	s := New(dir, cfg)
	r, err := s.First()
	if err != nil {
		t.Fatal(err)
	}
	populate(t, r, newOwner(t), "Ann")
	if err := r.SetPolicies(func(p *Policies) { p.Share = config.PolicyHost }); err != nil {
		t.Fatal(err)
	}
	got := files(t, dir)
	for _, name := range []string{MembersFile, StateFile, hostdocs.RegistryFile, hostdocs.RulesFile, hostdocs.PassesFile} {
		if _, ok := got[name]; !ok {
			t.Errorf("no %s in the data directory", name)
		}
		delete(got, name)
	}
	if len(got) != 0 {
		t.Errorf("files an older version does not know: %v", got)
	}
	if cfg.Get().SharePolicy != config.PolicyHost {
		t.Fatal("the policy is not in the settings")
	}
	s.SetFirstPolicies(func(p *Policies) { p.Music = config.PolicyNobody })
	if r.Policies().Music != config.PolicyNobody {
		t.Fatal("the first room does not see the settings")
	}
	if again, _ := s.First(); again != r {
		t.Fatal("two objects for one room")
	}
}

func TestADamagedFileStopsItsRoomOnly(t *testing.T) {
	for _, name := range []string{MembersFile, StateFile, PoliciesFile, hostdocs.RegistryFile, hostdocs.RulesFile, hostdocs.PassesFile} {
		for _, content := range []string{"", "{", "{}"} {
			dir := t.TempDir()
			cfg := config.Open("")
			o := newOwner(t)
			s := New(dir, cfg)
			populate(t, further(t, s, roomB), o, "Bea")
			populate(t, further(t, s, roomC), o, "Cy")
			path := filepath.Join(roomDir(dir, roomB), name)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			s = New(dir, cfg) // the next start
			err := open(s, roomB, o)
			var bad *DamagedError
			if !errors.As(err, &bad) || bad.Room != roomB || bad.File != name {
				t.Fatalf("%s = %q: %v", name, content, err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != content {
				t.Fatalf("%s = %q was overwritten: %q %v", name, content, got, err)
			}
			if err := open(s, roomC, o); err != nil {
				t.Fatalf("%s damaged in B stops C: %v", name, err)
			}
			if _, err := s.First(); err != nil {
				t.Fatalf("%s damaged in B stops the first room: %v", name, err)
			}
		}
	}
}

func open(s *Rooms, id e2e.RoomID, o owner) error {
	r, err := s.Further(id)
	if err != nil {
		return err
	}
	_, err = r.OpenDocs(o.id, o.sign)
	return err
}

// A directory holds the room its name says, and the documents of another room
// (here B's, copied into C) are refused.
func TestARoomRefusesAnotherRoomsFiles(t *testing.T) {
	dir := t.TempDir()
	o := newOwner(t)
	s := New(dir, config.Open(""))
	populate(t, further(t, s, roomB), o, "Bea")
	populate(t, further(t, s, roomC), o, "Cy")
	fromB := files(t, roomDir(dir, roomB))
	original := files(t, roomDir(dir, roomC))
	for _, name := range []string{StateFile, hostdocs.RegistryFile, hostdocs.RulesFile, hostdocs.PassesFile} {
		path := filepath.Join(roomDir(dir, roomC), name)
		if err := os.WriteFile(path, []byte(fromB[name]), 0o600); err != nil {
			t.Fatal(err)
		}
		var bad *DamagedError
		if err := open(New(dir, config.Open("")), roomC, o); !errors.As(err, &bad) || bad.File != name {
			t.Fatalf("B's %s in C: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(original[name]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAMissingFileIsNoEmptyRoom(t *testing.T) {
	for _, name := range []string{MembersFile, StateFile, PoliciesFile} {
		dir := t.TempDir()
		further(t, New(dir, config.Open("")), roomB)
		if err := os.Remove(filepath.Join(roomDir(dir, roomB), name)); err != nil {
			t.Fatal(err)
		}
		var bad *DamagedError
		if _, err := New(dir, config.Open("")).Further(roomB); !errors.As(err, &bad) || bad.File != name {
			t.Fatalf("%s missing: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(roomDir(dir, roomB), name)); err == nil {
			t.Fatalf("%s was made again", name)
		}
	}
}

func TestCreateDeleteAndWhatAnInterruptionLeaves(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Open("")
	s := New(dir, cfg)
	if _, err := s.Further(roomB); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("a room that was never made: %v", err)
	}
	further(t, s, roomB)
	if err := s.Create(roomB, DefaultPolicies()); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v", err)
	}
	first, err := s.First()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Create(first.ID(), DefaultPolicies()); !errors.Is(err, ErrExists) {
		t.Fatalf("create with the first room's ID: %v", err)
	}

	// A creation that stopped before the rename, a deletion that stopped after it,
	// and things that are none of ours.
	root := filepath.Join(dir, RoomsDir)
	leftNew := roomDir(dir, roomC) + newSuffix
	leftGone := roomDir(dir, e2e.RoomID{0xd}) + deletedSuffix
	other := filepath.Join(root, "notes.deleted")
	for _, d := range []string{leftNew, leftGone, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, MembersFile), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s = New(dir, cfg)
	if _, err := s.Further(roomC); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("a half made room: %v", err)
	}
	if err := s.Recover(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{leftNew: false, leftGone: false, other: true, roomDir(dir, roomB): true} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: there %v, want %v", path, err == nil, want)
		}
	}
	// The interrupted creation can be made again.
	further(t, s, roomC)

	if err := s.Delete(roomB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Further(roomB); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("a deleted room: %v", err)
	}
	for _, p := range []string{roomDir(dir, roomB), roomDir(dir, roomB) + deletedSuffix} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	if err := s.Delete(roomB); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.Further(roomC); err != nil {
		t.Fatalf("deleting B took C: %v", err)
	}
}

func TestADamagedFirstRoomLeavesTheOthers(t *testing.T) {
	for name, want := range map[string]error{MembersFile: ErrMembersDamaged, StateFile: ErrStateDamaged} {
		dir := t.TempDir()
		s := New(dir, config.Open(""))
		further(t, s, roomB)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		s = New(dir, config.Open(""))
		if _, err := s.First(); err != want {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := s.Further(roomB); err != nil {
			t.Fatalf("%s damaged in the first room stops B: %v", name, err)
		}
	}
}

// The records of unfinished approvals are kept over a restart, the file goes
// with the last one, and a damaged one is an error and stays.
func TestUndoRecords(t *testing.T) {
	dir := t.TempDir()
	room := func() *Room {
		t.Helper()
		settings := config.Open("")
		r, err := New(dir, settings).First()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := room()
	want := []Undo{{Relay: [32]byte{1}, Device: [32]byte{2}, Was: true}, {Relay: [32]byte{3}, Device: [32]byte{4}, Once: true, Version: 7}}
	if err := r.SetUndos(want); err != nil {
		t.Fatal(err)
	}
	if got, err := room().Undos(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("reloaded: %+v %v", got, err)
	}
	path := filepath.Join(dir, UndoFile)
	if err := r.SetUndos(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file stays: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"x":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var damaged *DamagedError
	if _, err := room().Undos(); !errors.As(err, &damaged) {
		t.Fatalf("damaged: %v", err)
	}
	if b, _ := os.ReadFile(path); len(b) == 0 {
		t.Fatal("the damaged file was replaced")
	}
}
