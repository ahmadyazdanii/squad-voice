package hostdocs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"squadvoice/internal/e2e"
)

func (f *fixture) name(t *testing.T, d *Docs, name string) *e2e.RoomName {
	t.Helper()
	signed, err := d.RoomName(name)
	if err != nil {
		t.Fatal(err)
	}
	n, err := e2e.ParseSignedRoomName(signed, f.id)
	if err != nil || n.Room != f.st.Room() {
		t.Fatal(err)
	}
	return n
}

func TestRoomNameVersionsOnlyGoUp(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	a := f.name(t, d, "Alpha")
	first, _ := d.RoomName("Alpha")
	if again, _ := d.RoomName("  Alpha "); !bytes.Equal(again, first) {
		t.Fatal("the same name was signed again")
	}
	b := f.name(t, d, "Beta")
	if a.Version == 0 || b.Version <= a.Version {
		t.Fatal(a.Version, b.Version)
	}
	if none, err := d.RoomName(""); err != nil || none != nil {
		t.Fatal("a room with no name handed one out", err)
	}
	// A restart keeps the document, and a new name goes above it.
	d = f.open(t)
	if got := f.name(t, d, "Beta"); got.Version != b.Version {
		t.Fatal(got.Version, b.Version)
	}
	c := f.name(t, d, "Gamma")
	if c.Version <= b.Version {
		t.Fatal(c.Version, b.Version)
	}
	// The document is lost: the counter alone keeps the version going up.
	if err := os.Remove(filepath.Join(f.dir, NameFile)); err != nil {
		t.Fatal(err)
	}
	d = f.open(t)
	e := f.name(t, d, "Delta")
	if e.Version <= c.Version {
		t.Fatal(e.Version, c.Version)
	}
	// The counter is lost (a version before 2.2 rewrote room.json): the document
	// alone does.
	state := filepath.Join(f.dir, "room.json")
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	cut := bytes.Index(raw, []byte(`,"nameReserved"`))
	if cut < 0 {
		t.Fatalf("no counter in %s", raw)
	}
	if err := os.WriteFile(state, append(raw[:cut:cut], '}'), 0o600); err != nil {
		t.Fatal(err)
	}
	d = f.open(t)
	if g := f.name(t, d, "Epsilon"); g.Version <= e.Version {
		t.Fatal(g.Version, e.Version)
	}
}

func TestDamagedRoomNameFile(t *testing.T) {
	f := newFixture(t)
	a := f.name(t, f.open(t), "Alpha")
	if err := os.WriteFile(filepath.Join(f.dir, NameFile), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	var bad *DamagedError
	if _, err := OpenStrict(f.dir, f.st.Room(), f.id, f.priv, f.st); !errors.As(err, &bad) || bad.File != NameFile {
		t.Fatal(err)
	}
	if b := f.name(t, f.open(t), "Alpha"); b.Version <= a.Version {
		t.Fatal(b.Version, a.Version)
	}
}
