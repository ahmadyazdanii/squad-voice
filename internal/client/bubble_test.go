package client

import (
	"hash/fnv"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// The bubble helpers of this package and of its external tests
// (docs/13-testing.md, tier 2).

// slowBubble is when a bubble test reports its real time. It never fails a
// test: how long one takes depends on the load of the machine.
const slowBubble = 2 * time.Second

// testNet is the in-memory network of one bubble test. The server is on the
// default host 10.0.0.1; every device the test adds gets a host of its own,
// 10.0.1.1, 10.0.1.2, ...
type testNet struct {
	nw       *memnet.Network
	next     atomic.Uint32
	stampsMu sync.Mutex
	stamps   map[[32]byte]*proto.Stamper
}

var testNets sync.Map // testing.TB -> *testNet

func netOfTest(t testing.TB) *testNet {
	v, _ := testNets.Load(t)
	n, _ := v.(*testNet)
	return n
}

// Bubble runs f inside a testing/synctest bubble with virtual time, on a seeded
// memnet network. The seed is the test's name; it also seeds crypto/rand, so
// that keys (which decide who opens a pairwise channel) are the same in every
// run. No test inside may call t.Parallel.
func Bubble(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	h := fnv.New64a()
	h.Write([]byte(t.Name()))
	seed := h.Sum64()
	cryptotest.SetGlobalRandom(t, seed)
	start := time.Now()
	synctest.Test(t, func(t *testing.T) {
		testNets.Store(t, &testNet{nw: memnet.New(seed)})
		defer testNets.Delete(t)
		f(t)
	})
	if d := time.Since(start); d > slowBubble {
		t.Logf("took %v of real time: a busy machine, or a wait on real I/O", d)
	}
}

// MemNet is the network of the bubble test t runs in; nil in a real-socket test.
func MemNet(t testing.TB) *memnet.Network {
	if n := netOfTest(t); n != nil {
		return n.nw
	}
	return nil
}

// Device is a new host on the network of t; nil (the real network) in a
// real-socket test.
func Device(t testing.TB) udpsock.Network {
	n := netOfTest(t)
	if n == nil {
		return nil
	}
	return n.nw.Host(netip.AddrFrom4([4]byte{10, 0, 1, byte(n.next.Add(1))}))
}

// StamperOf is the Init stamper of a device key in the test t: one per key, like
// the one a real device keeps (proto.DefaultStamper would be one counter for the
// whole process, carried from one bubble's clock into the next).
func StamperOf(t testing.TB, key [32]byte) *proto.Stamper {
	n := netOfTest(t)
	if n == nil {
		return nil
	}
	n.stampsMu.Lock()
	defer n.stampsMu.Unlock()
	if n.stamps == nil {
		n.stamps = map[[32]byte]*proto.Stamper{}
	}
	if n.stamps[key] == nil {
		n.stamps[key] = proto.NewStamper(nil, nil)
	}
	return n.stamps[key]
}
