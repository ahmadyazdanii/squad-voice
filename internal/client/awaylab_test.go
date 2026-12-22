package client

import (
	"crypto/ed25519"
	"crypto/rand"
	"sort"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// The away lab: members of a room on a relay without its owner, wired to each
// other through a forwarder stand-in the test controls. There are no sockets and
// no goroutines of the session: the test pumps every member itself and moves the
// datagrams, so a forwarder that lies (swaps user IDs, invents members, serves
// old documents, replays) is a few lines of test code. The lab runs in a Bubble:
// its time is virtual, and the members keep the product's timers.

type labOwner struct {
	x    proto.Keypair
	sign ed25519.PrivateKey
	id   e2e.PublicIdentity
	room e2e.RoomID
}

func newLabOwner(t testing.TB) *labOwner {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	o := &labOwner{x: k, sign: priv, id: e2e.PublicIdentity{X25519: k.Public, Ed25519: pub}}
	rand.Read(o.room[:])
	return o
}

type labNode struct {
	lab  *lab
	name string
	uid  uint8
	x    proto.Keypair
	sign ed25519.PrivateKey
	id   e2e.PublicIdentity
	s    *Session
	m    *member
	gone bool

	mu     sync.Mutex
	heard  map[uint8]int // opened voice packets by sender user ID
	docs   int
	seqNum uint16
}

type labDatagram struct {
	from, to uint8
	op       []byte
}

// lab is the forwarder stand-in.
type lab struct {
	t     *testing.T
	owner *labOwner

	mu      sync.Mutex
	nodes   map[uint8]*labNode
	hostUID uint8
	queue   []labDatagram
	// filter sees every datagram on its way and returns what is delivered
	// instead (nil: the datagram itself).
	filter func(d labDatagram) []labDatagram
	// issued counts the passes signed in this lab (their issue numbers).
	issued uint32
	// seen is everything that was sent.
	seen []labDatagram
}

func newLab(t *testing.T) *lab {
	return &lab{t: t, owner: newLabOwner(t), nodes: map[uint8]*labNode{}}
}

// device makes a device that is not in the room yet.
func (l *lab) device(name string, uid uint8, tweak func(*Config)) *labNode {
	l.t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		l.t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	return l.deviceKeys(name, uid, k, priv, e2e.PublicIdentity{X25519: k.Public, Ed25519: pub}, tweak)
}

// deviceKeys makes a device with these keys (a restart of a device).
func (l *lab) deviceKeys(name string, uid uint8, k proto.Keypair, priv ed25519.PrivateKey, id e2e.PublicIdentity, tweak func(*Config)) *labNode {
	n := &labNode{lab: l, name: name, uid: uid, x: k, sign: priv, id: id, heard: map[uint8]int{}}
	cfg := Config{Key: k, Sign: priv, Name: name}
	if tweak != nil {
		tweak(&cfg)
	}
	n.s = New(cfg)
	n.s.tgt = target{host: l.owner.x.Public, relay: true, hostID: l.owner.id, room: l.owner.room}
	n.m = newMember(n.s, k, priv, l.owner.room, l.owner.id, false)
	n.m.tx = func(to uint8, op []byte) bool {
		l.send(n.uid, to, op)
		return true
	}
	n.s.mp.Store(n.m)
	l.t.Cleanup(func() { n.m.close() })
	return n
}

// registry signs a registry with the entries of the nodes (all with the switch on).
func (l *lab) registry(version uint32, nodes ...*labNode) []byte {
	l.t.Helper()
	var es []e2e.RegistryEntry
	for _, n := range nodes {
		es = append(es, e2e.RegistryEntry{Identity: n.id, Name: n.name, Flags: e2e.RegistryCanJoinWithoutOwner})
	}
	return l.registryEntries(version, es)
}

func (l *lab) registryEntries(version uint32, es []e2e.RegistryEntry) []byte {
	return l.registryEnded(version, nil, es)
}

// registryEnded signs a registry that lists ended guest passes.
func (l *lab) registryEnded(version uint32, ended []e2e.PassID, es []e2e.RegistryEntry) []byte {
	l.t.Helper()
	sort.Slice(es, func(i, j int) bool { return string(es[i].Identity.X25519[:]) < string(es[j].Identity.X25519[:]) })
	b, err := (&e2e.Registry{Room: l.owner.room, Version: version, Owner: l.owner.id, Entries: es, Ended: ended}).Sign(l.owner.sign)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

func (l *lab) pass(n *labNode) []byte {
	b, _ := l.passID(n)
	return b
}

// passID signs a pass for the node and returns it with its ID.
func (l *lab) passID(n *labNode) ([]byte, e2e.PassID) {
	l.t.Helper()
	var id e2e.PassID
	rand.Read(id[:])
	l.issued++
	b, err := (&e2e.GuestPass{Room: l.owner.room, ID: id, Issue: l.issued, Guest: n.id, Name: n.name}).Sign(l.owner.sign)
	if err != nil {
		l.t.Fatal(err)
	}
	return b, id
}

// join puts the node in the forwarder's room and brings its link up.
func (l *lab) join(n *labNode) {
	l.t.Helper()
	l.mu.Lock()
	l.nodes[n.uid] = n
	l.mu.Unlock()
	n.m.onLinkUp(n.uid)
	l.refresh()
}

// leave takes the node out of the room (its member is closed).
func (l *lab) leave(n *labNode) {
	l.mu.Lock()
	delete(l.nodes, n.uid)
	n.gone = true
	l.mu.Unlock()
	l.refresh()
}

// setOwner announces the owner's user ID (0: away) to everyone.
func (l *lab) setOwner(uid uint8) {
	l.mu.Lock()
	l.hostUID = uid
	l.mu.Unlock()
	l.refresh()
}

// refresh tells every member who is in the room and who the owner is, as the
// forwarder's Roster and Status do.
func (l *lab) refresh() {
	nodes := l.inOrder()
	var uids []uint8
	for _, n := range nodes {
		uids = append(uids, n.uid)
	}
	l.mu.Lock()
	host := l.hostUID
	l.mu.Unlock()
	for _, n := range nodes {
		n.m.onForwarderRoster(l.rosterFor(uids))
		n.m.onStatus(host)
		n.m.onAdmitted()
	}
}

func (l *lab) rosterFor(uids []uint8) []uint8 { return append([]uint8(nil), uids...) }

func (l *lab) send(from, to uint8, op []byte) {
	l.mu.Lock()
	d := labDatagram{from, to, append([]byte(nil), op...)}
	l.seen = append(l.seen, d)
	l.queue = append(l.queue, d)
	l.mu.Unlock()
}

// inject puts a datagram on the wire as if user from had sent it.
func (l *lab) inject(from, to uint8, op []byte) {
	l.mu.Lock()
	l.queue = append(l.queue, labDatagram{from, to, append([]byte(nil), op...)})
	l.mu.Unlock()
}

// deliver moves what is queued to its receivers.
func (l *lab) deliver() bool {
	l.mu.Lock()
	q := l.queue
	l.queue = nil
	f := l.filter
	l.mu.Unlock()
	for _, d := range q {
		out := []labDatagram{d}
		if f != nil {
			out = f(d)
		}
		for _, o := range out {
			l.mu.Lock()
			n := l.nodes[o.to]
			l.mu.Unlock()
			if n != nil && !n.gone {
				n.m.onPair(o.from, o.op)
			}
		}
	}
	return len(q) > 0
}

// inOrder is who is in the room, by user ID: every round goes the same way.
func (l *lab) inOrder() []*labNode {
	l.mu.Lock()
	defer l.mu.Unlock()
	nodes := make([]*labNode, 0, len(l.nodes))
	for _, n := range l.nodes {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].uid < nodes[j].uid })
	return nodes
}

// labTick is how often the lab pumps every member: more often than a session's
// own 40 ms tick, as that one is also woken by events, which the lab does not do.
const labTick = 4 * time.Millisecond

// run pumps everyone for d of virtual time.
func (l *lab) run(d time.Duration) { l.runEvery(d, labTick) }

// runEvery is run with a coarser tick, for spans of minutes.
func (l *lab) runEvery(d, tick time.Duration) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		l.step()
		time.Sleep(tick)
	}
}

func (l *lab) step() {
	nodes := l.inOrder()
	for _, n := range nodes {
		if !n.gone {
			n.m.pump(time.Now())
		}
	}
	for i := 0; i < 8 && l.deliver(); i++ {
	}
}

// until pumps until f is true or the time is up.
func (l *lab) until(what string, d time.Duration, f func() bool) {
	l.t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		l.step()
		if f() {
			return
		}
		time.Sleep(labTick)
	}
	l.t.Fatalf("not within %v of virtual time: %s", d, what)
}

// ---- voice -------------------------------------------------------------------

// say seals a voice packet of the node and returns what would be on the wire.
func (n *labNode) say() (epoch uint32, seq uint16, sealed []byte, err error) {
	n.mu.Lock()
	n.seqNum++
	seq = n.seqNum
	n.mu.Unlock()
	epoch, sealed, err = n.m.sealRoom(e2e.StreamVoice, func(ep uint32) []byte { return aadVoice(ep, seq, 0) }, []byte("opus-frame-of-"+n.name))
	return
}

// hear opens a packet as the node would, from a sender user ID.
func (n *labNode) hear(sender uint8, epoch uint32, seq uint16, sealed []byte) bool {
	pt, ok := n.m.open(sender, e2e.StreamVoice, epoch, aadVoice(epoch, seq, 0), sealed)
	return ok && len(pt) > 0
}

// canHear reports whether a fresh packet of from opens at to (sent under the
// user ID from has).
func (l *lab) canHear(to, from *labNode) bool {
	epoch, seq, sealed, err := from.say()
	if err != nil {
		return false
	}
	return to.hear(from.uid, epoch, seq, sealed)
}

// talkAll waits until every pair of the nodes hears each other.
func (l *lab) talkAll(what string, nodes ...*labNode) {
	l.t.Helper()
	l.until(what, 8*time.Second, func() bool {
		for _, a := range nodes {
			for _, b := range nodes {
				if a != b && !l.canHear(b, a) {
					return false
				}
			}
		}
		return true
	})
}

// namesOf returns the names the node shows, by user ID.
func (n *labNode) names() map[uint8]string { return n.m.names() }

// sentTo lists the datagrams a user sent to another.
func (l *lab) sentTo(from, to uint8) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := 0
	for _, d := range l.seen {
		if d.from == from && d.to == to {
			c++
		}
	}
	return c
}

// hostDevice makes the owner's own session in the lab (user ID uid): its
// documents come from docs, and nobody is vetted by the app, so a guest can only
// be listed by the pass it shows.
func (l *lab) hostDevice(uid uint8, docs func() ([]byte, []byte), ended func(id e2e.PassID, device [32]byte)) *labNode {
	o := l.owner
	hc := &HostConfig{Room: o.room, Epochs: &MemEpochs{}, Relay: true, Docs: docs, PassEnded: ended,
		KeyOf: func(u uint8) ([32]byte, bool) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if n := l.nodes[u]; n != nil {
				return n.x.Public, true
			}
			return [32]byte{}, false
		},
		Vet: func(e2e.PublicIdentity, string) bool { return false }}
	n := &labNode{lab: l, name: "Owner", uid: uid, x: o.x, sign: o.sign, id: o.id, heard: map[uint8]int{}}
	n.s = New(Config{Key: o.x, Sign: o.sign, Name: "Owner", Host: hc})
	n.s.tgt = target{host: o.x.Public, relay: true, direct: true, room: o.room}
	n.m = newMember(n.s, o.x, o.sign, o.room, o.id, true)
	n.m.tx = func(to uint8, op []byte) bool { l.send(n.uid, to, op); return true }
	n.s.mp.Store(n.m)
	l.t.Cleanup(func() { n.m.close() })
	return n
}
