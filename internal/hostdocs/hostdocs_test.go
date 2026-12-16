package hostdocs

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/members"
	"squadvoice/internal/roomstate"
)

type fixture struct {
	dir  string
	st   *roomstate.State
	id   e2e.PublicIdentity
	priv ed25519.PrivateKey
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f := &fixture{dir: t.TempDir(), priv: priv}
	f.id = e2e.PublicIdentity{Ed25519: pub}
	rand.Read(f.id.X25519[:])
	st, err := roomstate.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.st = st
	return f
}

func (f *fixture) open(t *testing.T) *Docs {
	t.Helper()
	st, err := roomstate.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.st = st
	d, err := Open(f.dir, st.Room(), f.id, f.priv, st)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func member(name string, added int, withSign bool) members.Member {
	m := members.Member{Name: name, Added: time.Unix(1_700_000_000+int64(added), 0)}
	rand.Read(m.Key[:])
	if withSign {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		m.Sign = pub
	}
	return m
}

func TestRegistryIsSignedVersionedAndOnlyChangesWithTheMembers(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	a, b := member("Ann", 1, true), member("Bob", 2, true)
	changed, err := d.UpdateRegistry([]members.Member{a, b})
	if err != nil || !changed {
		t.Fatalf("first update: %v %v", changed, err)
	}
	signed, r := d.Registry()
	if r.Version == 0 || len(r.Entries) != 2 {
		t.Fatalf("%+v", r)
	}
	// Anybody holding the host identity can verify it, nobody else can forge it.
	if _, err := e2e.ParseSignedRegistry(signed, f.id); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(signed)
	bad[len(bad)-1] ^= 1
	if _, err := e2e.ParseSignedRegistry(bad, f.id); err == nil {
		t.Fatal("tampered registry accepted")
	}
	// The flag defaults to on; a member can be switched off.
	for _, e := range r.Entries {
		if e.Flags&e2e.RegistryCanJoinWithoutOwner == 0 {
			t.Fatalf("flag off by default for %s", e.Name)
		}
	}
	// No change, no new version.
	if changed, _ := d.UpdateRegistry([]members.Member{b, a}); changed {
		t.Fatal("same members signed again")
	}
	b.NeedsOwner = true
	if changed, _ := d.UpdateRegistry([]members.Member{a, b}); !changed {
		t.Fatal("flag change not signed")
	}
	_, r2 := d.Registry()
	if r2.Version <= r.Version {
		t.Fatalf("version %d after %d", r2.Version, r.Version)
	}
	// Removing a member makes a new version without it.
	if changed, _ := d.UpdateRegistry([]members.Member{a}); !changed {
		t.Fatal("removal not signed")
	}
	_, r3 := d.Registry()
	if len(r3.Entries) != 1 || r3.Entries[0].Identity.X25519 != a.Key || r3.Version <= r2.Version {
		t.Fatalf("%+v", r3)
	}
}

func TestRegistrySkipsMembersWithoutASigningKeyAndBadNames(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	v1 := member("Old", 1, false)
	noName := member("", 2, true)
	badName := member("evil\x00name", 3, true)
	if _, err := d.UpdateRegistry([]members.Member{v1, noName, badName}); err != nil {
		t.Fatal(err)
	}
	_, r := d.Registry()
	if len(r.Entries) != 2 {
		t.Fatalf("entries %+v", r.Entries)
	}
	for _, e := range r.Entries {
		if e.Identity.X25519 == v1.Key {
			t.Fatal("a v1 member without a signing key is in the registry")
		}
		if e.Name == "" {
			t.Fatal("empty name")
		}
	}
}

func TestRegistryIsBounded(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	var list []members.Member
	for i := 0; i < MaxEntries+20; i++ {
		list = append(list, member(fmt.Sprintf("M%d", i), i, true))
	}
	if _, err := d.UpdateRegistry(list); err != nil {
		t.Fatal(err)
	}
	_, r := d.Registry()
	if len(r.Entries) != MaxEntries {
		t.Fatalf("%d entries", len(r.Entries))
	}
	// the oldest members are the ones left out
	for _, e := range r.Entries {
		if e.Name == "M0" || e.Name == "M19" {
			t.Fatalf("an old member made it in: %s", e.Name)
		}
	}
}

func TestVersionsGoUpAcrossRestartsEvenWithoutTheFiles(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	a := member("Ann", 1, true)
	d.UpdateRegistry([]members.Member{a})
	d.UpdateRules(Rules{Share: e2e.PolicyOwnerOnly})
	_, r1 := d.Registry()
	_, u1 := d.Rules()

	// restart: the files are read back
	d2 := f.open(t)
	_, r := d2.Registry()
	_, u := d2.Rules()
	if r == nil || r.Version != r1.Version || u == nil || u.Version != u1.Version {
		t.Fatal("documents not read back")
	}
	if changed, _ := d2.UpdateRegistry([]members.Member{a}); changed {
		t.Fatal("unchanged registry signed again after the restart")
	}

	// the files are lost: the counters still make newer versions
	os.Remove(filepath.Join(f.dir, RegistryFile))
	os.Remove(filepath.Join(f.dir, RulesFile))
	d3 := f.open(t)
	if s, _ := d3.Registry(); s != nil {
		t.Fatal("registry from nowhere")
	}
	d3.UpdateRegistry([]members.Member{a})
	d3.UpdateRules(Rules{Share: e2e.PolicyOwnerOnly})
	_, r3 := d3.Registry()
	_, u3 := d3.Rules()
	if r3.Version <= r1.Version || u3.Version <= u1.Version {
		t.Fatalf("versions went back: registry %d after %d, rules %d after %d", r3.Version, r1.Version, u3.Version, u1.Version)
	}
}

func TestRulesFollowTheSettings(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	changed, err := d.UpdateRules(Rules{Share: e2e.PolicyEveryone, Music: e2e.PolicyNobody, VideoLimitKbps: 3000, Locked: true})
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	signed, r := d.Rules()
	if r.Music != e2e.PolicyNobody || r.VideoLimitKbps != 3000 || !r.Locked {
		t.Fatalf("%+v", r)
	}
	if _, err := e2e.ParseSignedRules(signed, f.id); err != nil {
		t.Fatal(err)
	}
	if changed, _ := d.UpdateRules(Rules{Music: e2e.PolicyNobody, VideoLimitKbps: 3000, Locked: true}); changed {
		t.Fatal("same rules signed again")
	}
	if changed, _ := d.UpdateRules(Rules{Music: e2e.PolicyNobody, VideoLimitKbps: 3000}); !changed {
		t.Fatal("unlock not signed")
	}
}

// Documents carried in a resume state are adopted only if they verify, belong
// to this room and owner, and are newer.
func TestAdoptTakesOnlyNewerDocumentsOfThisRoomAndOwner(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	a := member("Ann", 1, true)
	d.UpdateRegistry([]members.Member{a})
	old, _ := d.Registry()
	b := member("Bob", 2, true)
	d.UpdateRegistry([]members.Member{a, b})
	cur, rc := d.Registry()

	if err := d.Adopt(old, nil); err != nil {
		t.Fatal(err)
	}
	if s, r := d.Registry(); !bytes.Equal(s, cur) || r.Version != rc.Version {
		t.Fatal("an older registry replaced the newer")
	}
	// a registry signed by someone else
	other := newFixture(t)
	od := other.open(t)
	od.UpdateRegistry([]members.Member{a, b, member("Eve", 3, true)})
	foreign, _ := od.Registry()
	d.Adopt(foreign, nil)
	if s, _ := d.Registry(); !bytes.Equal(s, cur) {
		t.Fatal("a foreign registry was adopted")
	}
	d.Adopt([]byte("garbage"), []byte{1, 2, 3})
	if s, _ := d.Registry(); !bytes.Equal(s, cur) {
		t.Fatal("garbage changed the registry")
	}
	// A fresh host with a lost data directory takes the carried registry and
	// continues above its version.
	g := &fixture{dir: t.TempDir(), id: f.id, priv: f.priv}
	st, _ := roomstate.Open(g.dir)
	// same room, as a resume restores it
	st.Adopt(f.st.Room(), 0)
	d2, err := Open(g.dir, st.Room(), g.id, g.priv, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := d2.Adopt(cur, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := d2.Registry(); !bytes.Equal(s, cur) {
		t.Fatal("carried registry not adopted")
	}
	d2.UpdateRegistry([]members.Member{a})
	if _, r := d2.Registry(); r.Version <= rc.Version {
		t.Fatalf("version %d does not continue above %d", r.Version, rc.Version)
	}
}

func TestEndedPassesTravelInTheRegistryAndSurviveRestartAndUpdates(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	a := member("Ann", 1, true)
	if _, err := d.UpdateRegistry([]members.Member{a}); err != nil {
		t.Fatal(err)
	}
	_, r0 := d.Registry()
	id1, id2 := e2e.PassID{1}, e2e.PassID{2}
	if ok, err := d.EndPass(id1); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	signed1, r1 := d.Registry()
	if r1.Version <= r0.Version || len(r1.Ended) != 1 || r1.Ended[0] != id1 || len(r1.Entries) != 1 {
		t.Fatalf("%+v", r1)
	}
	// ending it again changes nothing, and neither does an update with the same members
	if ok, _ := d.EndPass(id1); ok {
		t.Fatal("a repeated EndPass signed a new version")
	}
	if changed, _ := d.UpdateRegistry([]members.Member{a}); changed {
		t.Fatal("an unchanged update signed a new version")
	}
	// a change of the members keeps the ended list
	b := member("Bob", 2, true)
	if changed, _ := d.UpdateRegistry([]members.Member{a, b}); !changed {
		t.Fatal("new member not signed")
	}
	if _, r := d.Registry(); len(r.Ended) != 1 || len(r.Entries) != 2 {
		t.Fatalf("%+v", r)
	}
	d.EndPass(id2)
	// a restart reads it back from registry.sig
	d2 := f.open(t)
	if !d2.EndedPass(id1) || !d2.EndedPass(id2) {
		t.Fatal("the ended passes were lost in a restart")
	}
	if changed, _ := d2.UpdateRegistry([]members.Member{a, b}); changed {
		t.Fatal("a restart changed the registry")
	}
	// an update restart carries the signed registry; without the file it is adopted
	dir2 := t.TempDir()
	st2, err := roomstate.Open(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.Adopt(f.st.Room(), 0); err != nil {
		t.Fatal(err)
	}
	d3, err := Open(dir2, st2.Room(), f.id, f.priv, st2)
	if err != nil {
		t.Fatal(err)
	}
	signed, _ := d2.Registry()
	if err := d3.Adopt(signed, nil); err != nil {
		t.Fatal(err)
	}
	if !d3.EndedPass(id2) {
		t.Fatal("the ended passes were lost in the update carry")
	}
	_ = signed1
}

func TestEndedPassesKeepTheNewest64(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	for i := 0; i < MaxEnded+10; i++ {
		if _, err := d.EndPass(e2e.PassID{byte(i), 7}); err != nil {
			t.Fatal(err)
		}
	}
	_, r := d.Registry()
	if len(r.Ended) != MaxEnded || r.Ended[0] != (e2e.PassID{10, 7}) || r.Ended[MaxEnded-1] != (e2e.PassID{byte(MaxEnded + 9), 7}) {
		t.Fatalf("%d, first %v last %v", len(r.Ended), r.Ended[0], r.Ended[len(r.Ended)-1])
	}
	if d.EndedPass(e2e.PassID{0, 7}) {
		t.Fatal("an old pass is still listed")
	}
}
