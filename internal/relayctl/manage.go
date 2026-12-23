package relayctl

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/udpsock"
)

// Room management (docs/14, 14.5): a session of its own with the relay's first
// room that creates, deletes and lists rooms. It is no member of any room, and it
// runs beside the owner's ordinary sessions. The same kind of session, with any
// room's key, is what an Approver works over. A relay keeps one manage session
// per room, so the app has one Manager or one Approver for a room, not both.

// Errors of a manage session, besides those of Dial and Controller.
var (
	// ErrNoManage: the relay is there and holds this key, but did not take the
	// manage session. A relay older than room management does that, and so does a
	// relay to a device that is not its owner (or that has no owner). The relay
	// stays silent in all of these, so they cannot be told apart: an app that
	// knows it is the owner says that the relay needs an update.
	ErrNoManage    = errors.New("relayctl: the relay does not manage rooms for this device (it needs an update, or this device is not its owner)")
	ErrNoRoom      = errors.New("relayctl: the relay has no such room")
	ErrRoomID      = errors.New("relayctl: that room ID cannot be used")
	ErrTooMany     = errors.New("relayctl: the relay holds no more rooms")
	ErrCapacity    = errors.New("relayctl: a room holds 2 to 16 people")
	ErrFirstRoom   = errors.New("relayctl: the first room cannot be deleted")
	ErrListChanged = errors.New("relayctl: the rooms kept changing while they were listed")
)

func roomError(code byte) error {
	switch code {
	case relaywire.RoomOK:
		return nil
	case relaywire.RoomNotFound:
		return ErrNoRoom
	case relaywire.RoomBadID:
		return ErrRoomID
	case relaywire.RoomTooMany:
		return ErrTooMany
	case relaywire.RoomCapacity:
		return ErrCapacity
	case relaywire.RoomFirst:
		return ErrFirstRoom
	default:
		return ErrUnavailable
	}
}

// Room is one room of a relay, as List returns it.
type Room struct {
	ID              e2e.RoomID
	Key             [32]byte // the room's public key
	First           bool
	Members         int
	Waiting         int
	RegistryVersion uint32
	RulesVersion    uint32
}

const (
	manageRetryEvery = 300 * time.Millisecond
	manageTimeout    = 6 * time.Second
	// probeFor is how long DialManage looks for a relay that did not answer.
	probeFor = time.Second
	// listTries is how often List starts again when the rooms change under it.
	listTries = 3
)

// Manager is a manage session. It is safe for concurrent use. It does not
// reconnect: when the relay ends it, Done is closed. A session that the relay has
// dropped without a word (a newer one replaced it, or it was silent too long)
// shows as ErrNoAnswer; close it and dial again.
type Manager struct {
	// RetryEvery is how often an unanswered request is sent again (default 300 ms)
	// and Timeout how long one waits for the answer in total (default 6 s). Set them
	// before the first request.
	RetryEvery, Timeout time.Duration

	sock udpsock.PacketConn
	ps   *proto.Session
	to   netip.AddrPort
	done chan struct{}
	once sync.Once
	err  error // set before done is closed
	wg   sync.WaitGroup

	mu      sync.Mutex
	req     uint32
	waiters map[uint32]chan []byte

	// approval, set before the first datagram is read, takes the approval messages
	// on the read goroutine.
	approval func(pl []byte)
}

// DialManage opens a manage session. cfg.Key must be the owner's device key.
// The errors tell apart, as far as a silent relay allows: ErrUnreachable (nothing
// answers), ErrNoManage and ErrUpdateRequired.
func DialManage(ctx context.Context, cfg DialConfig) (*Manager, error) {
	return dialManage(ctx, cfg, nil)
}

func dialManage(ctx context.Context, cfg DialConfig, approval func(pl []byte)) (*Manager, error) {
	h, err := handshake(ctx, &cfg, [32]byte{}, proto.InitPayload{Mode: proto.ModeManage})
	if errors.Is(err, ErrUnreachable) && h.in != nil {
		there, perr := probe(ctx, &cfg, h.in)
		switch {
		case perr != nil:
			return nil, perr
		case there:
			return nil, ErrNoManage
		}
	}
	if err != nil {
		return nil, err
	}
	m := &Manager{sock: h.sock, ps: h.ps, to: h.from, done: make(chan struct{}),
		RetryEvery: manageRetryEvery, Timeout: manageTimeout, waiters: map[uint32]chan []byte{}, approval: approval}
	m.wg.Add(2)
	go func() { defer m.wg.Done(); m.readLoop() }()
	go func() { defer m.wg.Done(); m.keepAlive(cfg.PingEvery) }()
	return m, nil
}

// probe asks whether the relay is there at all: it answers an Init of another
// protocol version to anyone who has the room's key, without looking at who it
// is or keeping anything.
func probe(ctx context.Context, cfg *DialConfig, in *proto.Initiator) (bool, error) {
	sock, err := udpsock.Or(cfg.Network).Listen("udp", netip.AddrPortFrom(netip.IPv6Unspecified(), 0))
	if err != nil {
		return false, err
	}
	defer sock.Close()
	d := in.VersionProbe()
	buf := make([]byte, udpsock.ReadBufSize)
	for deadline := time.Now().Add(probeFor); time.Now().Before(deadline); {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		for _, c := range cfg.Relay.Candidates {
			_, _ = sock.WriteToUDPAddrPort(d, c)
		}
		_ = sock.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		for {
			n, _, err := sock.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			if in.IsUpdateRequired(buf[:n]) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (m *Manager) send(pl []byte) error {
	dg, err := m.ps.AppendData(nil, pl)
	if err != nil {
		return err
	}
	_, err = m.sock.WriteToUDPAddrPort(dg, m.to)
	return err
}

// keepAlive sends an empty payload now and then. The first one confirms the
// session; the later ones keep the relay from dropping it as silent. A manage
// session carries no Ping.
func (m *Manager) keepAlive(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		_ = m.send(nil)
		select {
		case <-m.done:
			return
		case <-t.C:
		}
	}
}

func (m *Manager) readLoop() {
	buf := make([]byte, udpsock.ReadBufSize)
	var re udpsock.ReadErrors
	for {
		n, _, err := m.sock.ReadFromUDPAddrPort(buf)
		if err != nil {
			if re.Handle(err) {
				m.end(nil)
				return
			}
			continue
		}
		re.OK()
		pl, _, err := m.ps.Open(nil, buf[:n])
		if err != nil || len(pl) == 0 {
			continue
		}
		switch pl[0] {
		case relaywire.MsgRoomCreated, relaywire.MsgRoomAck, relaywire.MsgRoomList:
			if len(pl) < 5 {
				continue
			}
			m.mu.Lock()
			if ch := m.waiters[requestOf(pl)]; ch != nil {
				select {
				case ch <- pl:
				default: // a second answer to a repeated request
				}
			}
			m.mu.Unlock()
		case relaywire.MsgAck, relaywire.MsgWaitingList, proto.MsgPairS2C:
			if m.approval != nil {
				m.approval(pl)
			}
		case proto.MsgBye:
			m.end(ErrEnded)
			return
		}
	}
}

func requestOf(pl []byte) uint32 {
	return uint32(pl[1])<<24 | uint32(pl[2])<<16 | uint32(pl[3])<<8 | uint32(pl[4])
}

// request sends the message built by build until answer takes one of the replies
// to it, or gives up.
func (m *Manager) request(ctx context.Context, build func(req uint32) []byte, answer func(pl []byte) bool) error {
	m.mu.Lock()
	m.req++
	if m.req == 0 {
		m.req++
	}
	req := m.req
	ch := make(chan []byte, 1)
	m.waiters[req] = ch
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.waiters, req)
		m.mu.Unlock()
	}()
	select {
	case <-m.done:
		return m.ended()
	default:
	}
	msg := build(req)
	deadline := time.NewTimer(m.Timeout)
	defer deadline.Stop()
	tick := time.NewTicker(m.RetryEvery)
	defer tick.Stop()
	for send := true; ; {
		if send {
			if err := m.send(msg); err != nil {
				return err
			}
		}
		send = false
		select {
		case pl := <-ch:
			if answer(pl) {
				return nil
			}
		case <-tick.C:
			send = true
		case <-deadline.C:
			return ErrNoAnswer
		case <-m.done:
			return m.ended()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// failed reports whether pl is a RoomAck that refuses a request, and as what.
func failed(pl []byte) (error, bool) {
	a, err := relaywire.ParseRoomAck(pl)
	if err != nil || a.Code == relaywire.RoomOK {
		return nil, false
	}
	return roomError(a.Code), true
}

// Create makes a room with this ID and returns its public key. A room that
// exists is answered with its key and left as it is, so Create may be repeated.
// capacity 0 means the largest. The ID must be random and new: see docs/14, 14.2.
func (m *Manager) Create(ctx context.Context, room e2e.RoomID, capacity int) (key [32]byte, err error) {
	if capacity < 0 || capacity > 255 {
		return key, ErrCapacity
	}
	var refused error
	err = m.request(ctx, func(req uint32) []byte {
		return relaywire.AppendCreateRoom(nil, relaywire.CreateRoom{Request: req, Room: room, Capacity: uint8(capacity)})
	}, func(pl []byte) bool {
		if c, err := relaywire.ParseRoomCreated(pl); err == nil {
			key = c.Key
			return true
		}
		e, ok := failed(pl)
		refused = e
		return ok
	})
	if err == nil {
		err = refused
	}
	return key, err
}

// Delete removes a room for good. Deleting a room that was deleted before
// succeeds; a room the relay never had is ErrNoRoom.
func (m *Manager) Delete(ctx context.Context, room e2e.RoomID) error {
	var refused error
	err := m.request(ctx, func(req uint32) []byte {
		return relaywire.AppendDeleteRoom(nil, relaywire.DeleteRoom{Request: req, Room: room})
	}, func(pl []byte) bool {
		a, err := relaywire.ParseRoomAck(pl)
		refused = roomError(a.Code)
		return err == nil
	})
	if err != nil {
		return err
	}
	return refused
}

// List returns the rooms, the first one first. A list of more than one page is
// taken only if no room was created or deleted between its pages.
func (m *Manager) List(ctx context.Context) ([]Room, error) {
	for range listTries {
		var rooms []Room
		var first relaywire.RoomList
		for {
			page, err := m.page(ctx, uint8(len(rooms)))
			if err != nil {
				return nil, err
			}
			if len(rooms) == 0 {
				first = page
			} else if page.Generation != first.Generation || page.Total != first.Total {
				break // start again
			}
			for _, e := range page.Rooms {
				rooms = append(rooms, Room{ID: e.ID, Key: e.Key, First: e.First, Members: int(e.Members), Waiting: int(e.Waiting),
					RegistryVersion: e.RegistryVersion, RulesVersion: e.RulesVersion})
			}
			if len(rooms) == int(first.Total) {
				return rooms, nil
			}
		}
	}
	return nil, ErrListChanged
}

func (m *Manager) page(ctx context.Context, offset uint8) (page relaywire.RoomList, err error) {
	var refused error
	err = m.request(ctx, func(req uint32) []byte {
		return relaywire.AppendListRooms(nil, relaywire.ListRooms{Request: req, Offset: offset})
	}, func(pl []byte) bool {
		if l, err := relaywire.ParseRoomList(pl); err == nil && l.Offset == offset {
			page = l
			return true
		}
		e, ok := failed(pl)
		refused = e
		return ok
	})
	if err == nil {
		err = refused
	}
	return page, err
}

// Done is closed when the session ended; Err then says why (nil: closed here).
func (m *Manager) Done() <-chan struct{} { return m.done }

// Err returns why the session ended.
func (m *Manager) Err() error {
	select {
	case <-m.done:
		return m.err
	default:
		return nil
	}
}

func (m *Manager) ended() error {
	if m.err != nil {
		return m.err
	}
	return ErrClosed
}

func (m *Manager) end(err error) {
	m.once.Do(func() {
		m.err = err
		close(m.done)
		m.sock.Close()
	})
}

// Close closes the session and tells the relay, so that people who wait for an
// approval learn at once that none will come. If that is lost, the relay drops
// the session when it has been silent long enough, or when another one replaces
// it.
func (m *Manager) Close() {
	select {
	case <-m.done:
	default:
		for range 3 {
			_ = m.send([]byte{relaywire.MsgManageClose})
		}
	}
	m.abandon()
}

// abandon is Close without telling the relay.
func (m *Manager) abandon() {
	m.end(nil)
	m.wg.Wait()
}
