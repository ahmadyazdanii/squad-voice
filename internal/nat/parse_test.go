package nat

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

func goodPCPAnswer() []byte {
	r := make([]byte, 60)
	r[0], r[1] = 2, 0x81
	binary.BigEndian.PutUint32(r[4:], 3600)
	copy(r[24:36], []byte("nonce-nonce!"))
	r[36] = 17
	binary.BigEndian.PutUint16(r[40:], 7788)
	binary.BigEndian.PutUint16(r[42:], 7790)
	ip := v4in6(netip.MustParseAddr("203.0.113.7"))
	copy(r[44:], ip[:])
	return r
}

func TestPCPRequestLayout(t *testing.T) {
	var n [12]byte
	copy(n[:], "abcdefghijkl")
	b := buildPCPMap(netip.MustParseAddr("192.0.2.5"), n, 7788, 7788, 3600)
	if len(b) != 60 || b[0] != 2 || b[1] != 1 || binary.BigEndian.Uint32(b[4:]) != 3600 ||
		string(b[24:36]) != "abcdefghijkl" || b[36] != 17 || binary.BigEndian.Uint16(b[40:]) != 7788 {
		t.Fatalf("%x", b)
	}
	if b[18] != 0xff || b[19] != 0xff || b[20] != 192 || b[23] != 5 {
		t.Fatalf("client address %x", b[8:24])
	}
}

func TestParsePCPStrictLengths(t *testing.T) {
	good := goodPCPAnswer()
	a, err := parsePCPMap(good)
	if err != nil || a.External != 7790 || a.Internal != 7788 || a.Lifetime != 3600 || a.ExtIP.String() != "203.0.113.7" {
		t.Fatal(a, err)
	}
	for n := 0; n < 60; n++ {
		if n < 24 {
			if _, err := parsePCPMap(good[:n]); err == nil {
				t.Fatalf("%d bytes accepted", n)
			}
			continue
		}
		// A short answer is only acceptable as an error answer with a result code.
		if n%4 == 0 {
			if _, err := parsePCPMap(good[:n]); err == nil {
				t.Fatalf("%d-byte success answer accepted", n)
			}
		}
	}
	if _, err := parsePCPMap(append(good[:60:60], 0)); err == nil {
		t.Fatal("length not a multiple of 4")
	}
	if _, err := parsePCPMap(append(good[:60:60], make([]byte, 1100)...)); err == nil {
		t.Fatal("too long")
	}
	req := append([]byte(nil), good...)
	req[1] = 1
	if _, err := parsePCPMap(req); err == nil {
		t.Fatal("a request taken for an answer")
	}
	wrongOp := append([]byte(nil), good...)
	wrongOp[1] = 0x82
	if _, err := parsePCPMap(wrongOp); err == nil {
		t.Fatal("wrong opcode")
	}
	un := make([]byte, 24)
	un[0], un[1], un[3] = 2, 0x81, 1
	if _, err := parsePCPMap(un); err != errPCPUnsupp {
		t.Fatal(err)
	}
	if _, err := parsePCPMap([]byte{0, 0x81, 0, 1, 0, 0, 0, 0}); err != errPCPUnsupp {
		t.Fatal("NAT-PMP format answer")
	}
	opts := append(good[:60:60], make([]byte, 8)...)
	if _, err := parsePCPMap(opts); err != nil {
		t.Fatal("options after the MAP body are allowed", err)
	}
}

func TestParseNATPMP(t *testing.T) {
	addr := []byte{0, 128, 0, 0, 0, 0, 0, 1, 203, 0, 113, 7}
	ip, _, err := parsePMPAddr(addr)
	if err != nil || ip.String() != "203.0.113.7" {
		t.Fatal(ip, err)
	}
	for n := 0; n < len(addr); n++ {
		if _, _, err := parsePMPAddr(addr[:n]); err == nil {
			t.Fatalf("%d bytes accepted", n)
		}
	}
	if _, _, err := parsePMPAddr(append(addr[:12:12], 0)); err == nil {
		t.Fatal("too long")
	}
	if _, _, err := parsePMPAddr([]byte{0, 128, 0, 3, 0, 0, 0, 1, 0, 0, 0, 0}); err == nil {
		t.Fatal("result 3 accepted")
	}
	m := make([]byte, 16)
	m[1] = 129
	binary.BigEndian.PutUint16(m[8:], 7788)
	binary.BigEndian.PutUint16(m[10:], 7799)
	binary.BigEndian.PutUint32(m[12:], 3600)
	a, err := parsePMPMap(m)
	if err != nil || a.External != 7799 || a.Internal != 7788 || a.Lifetime != 3600 {
		t.Fatal(a, err)
	}
	for n := 0; n < 16; n++ {
		if a, err := parsePMPMap(m[:n]); err == nil && !(n == 8 && a.Code != 0) {
			t.Fatalf("%d bytes accepted", n)
		}
	}
	m[1] = 130
	if _, err := parsePMPMap(m); err == nil {
		t.Fatal("wrong opcode")
	}
	m[1], m[0] = 129, 2
	if _, err := parsePMPMap(m); err == nil {
		t.Fatal("wrong version")
	}
	r := buildPMPMap(7788, 7790, 3600)
	if len(r) != 12 || r[0] != 0 || r[1] != 1 || binary.BigEndian.Uint16(r[4:]) != 7788 || binary.BigEndian.Uint16(r[6:]) != 7790 ||
		binary.BigEndian.Uint32(r[8:]) != 3600 {
		t.Fatalf("%x", r)
	}
}

func FuzzParsePCP(f *testing.F) {
	f.Add(goodPCPAnswer())
	f.Add([]byte{0, 0x81, 0, 1, 0, 0, 0, 0})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := parsePCPMap(b)
		if err == nil && (len(b) < 60 || len(b)%4 != 0 || len(b) > 1100) {
			t.Fatalf("accepted %d bytes", len(b))
		}
		_ = a
	})
}

func FuzzParseNATPMP(f *testing.F) {
	f.Add([]byte{0, 128, 0, 0, 0, 0, 0, 1, 203, 0, 113, 7})
	f.Add([]byte{0, 129, 0, 0, 0, 0, 0, 1, 30, 108, 30, 112, 0, 0, 14, 16})
	f.Fuzz(func(t *testing.T, b []byte) {
		if _, _, err := parsePMPAddr(b); err == nil && len(b) != 12 {
			t.Fatalf("address answer of %d bytes accepted", len(b))
		}
		if a, err := parsePMPMap(b); err == nil && a.Code == 0 && len(b) != 16 {
			t.Fatalf("map answer of %d bytes accepted", len(b))
		}
	})
}
