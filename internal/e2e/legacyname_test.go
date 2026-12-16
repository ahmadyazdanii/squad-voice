package e2e

import "testing"

// A host that cleaned names less strictly (an older version) signed a roster
// with a name holding a U+034F; the roster must stay readable, and the name is
// then cleaned where it is shown (see the client).
func TestRosterWithAnOlderVersionsNameStaysReadable(t *testing.T) {
	h, a := newTestDevice(t, 1), newTestDevice(t, 2)
	r := testRoster(t, h, 3, a)
	r.Members[1].Name = "Ali\u034F\u0301\u0302\u0303\u0304" // laxer than today's cleaning
	signed, err := r.Sign(h.sign)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSignedRoster(signed, h.pub())
	if err != nil || got.Members[1].Name != r.Members[1].Name {
		t.Fatalf("%v %+v", err, got)
	}
	// Control characters were never allowed, and still are not.
	r.Members[1].Name = "Al\u202Eice"
	if _, err := r.Sign(h.sign); err == nil {
		t.Fatal("a bidi override was signed into the roster")
	}
}
