package server

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// The forwarder is blind by construction: no file of this package may import
// the end-to-end package (keys, sealing, opening), and the package never
// links code that could hold a content key.
func TestForwarderLinksNoContentCrypto(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			if p == "squadvoice/internal/e2e" || p == "squadvoice/internal/client" || strings.HasPrefix(p, "crypto/cipher") {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

// A mac1-valid Init of another protocol version is answered with the small
// update-required datagram, and nothing else; garbage and a bad mac1 get no
// answer at all.
func TestOtherVersionInitGetsUpdateRequired(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		in, err := proto.NewInitiator(kp(t), h.ident.Public, [32]byte{}, proto.InitPayload{TimestampMs: 1, Mode: proto.ModeMember})
		if err != nil {
			t.Fatal(err)
		}
		for _, ver := range []byte{1, 3} {
			d := append([]byte(nil), in.Datagram()...)
			d[1] = ver
			mk := proto.MAC1Key(h.ident.Public)
			mac := macOf(mk, d[:proto.InitNoiseEnd])
			copy(d[proto.InitNoiseEnd:proto.InitBodyLen], mac[:16])
			c := rawSocket(t)
			c.WriteToUDPAddrPort(d, h.addr())
			c.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 2000)
			n, _, err := c.ReadFromUDPAddrPort(buf)
			if err != nil {
				t.Fatalf("version %d: no answer", ver)
			}
			if n != proto.UpdateRequiredLen || n >= len(d) || buf[0] != proto.TypeUpdateRequired || buf[1] != proto.Version {
				t.Fatalf("version %d: answer % x", ver, buf[:n])
			}
			if _, err := proto.ParseUpdateRequired(buf[:n]); err != nil {
				t.Fatal(err)
			}
			settle() // everything the server sent has arrived: what is not queued now never comes
			c.SetReadDeadline(time.Now())
			if _, _, err := c.ReadFromUDPAddrPort(buf); err == nil {
				t.Fatal("more than one datagram")
			}
			d[40] ^= 1 // a bad mac1: nothing
			c.WriteToUDPAddrPort(d, h.addr())
			settle() // everything the server sent has arrived: what is not queued now never comes
			c.SetReadDeadline(time.Now())
			if _, _, err := c.ReadFromUDPAddrPort(buf); err == nil {
				t.Fatal("answered a bad mac1")
			}
		}
		if len(h.srv.Users()) != 1 {
			t.Fatal("the Init created state")
		}
	})
}

// The forwarder only routes pairwise messages between those who may talk: a
// waiting user can reach the host and nobody else.
func TestPairRoutingRules(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "A")
		h.join(t, a, false)
		w := h.rawInvite(t, "W")
		if !w.tryHandshake() {
			t.Fatal("handshake")
		}
		w.send(proto.AppendPing(nil, proto.Ping{}))
		until(t, "waiting", func() bool { return len(h.srv.Pending()) == 1 })
		hostUID := h.cli.Status().UserID
		// to the host: relayed (the host's tap sees a PairS2C for it)
		n0 := countPairTo(h, hostUID, w.uid)
		w.send(proto.AppendPairC2S(nil, hostUID, []byte{1, 2, 3}))
		until(t, "pair to the host", func() bool { return countPairTo(h, hostUID, w.uid) == n0+1 })
		// to another member: dropped
		n1 := countPairTo(h, a.Status().UserID, w.uid)
		w.send(proto.AppendPairC2S(nil, a.Status().UserID, []byte{1, 2, 3}))
		advance(300 * time.Millisecond)
		if countPairTo(h, a.Status().UserID, w.uid) != n1 || countPairTo(h, hostUID, w.uid) != n0+1 {
			t.Fatal("a waiting user reached somebody it must not")
		}
	})
}

func countPairTo(h *host, uid, from uint8) int {
	h.pairMu.Lock()
	defer h.pairMu.Unlock()
	return h.pairTo[[2]uint8{uid, from}]
}
