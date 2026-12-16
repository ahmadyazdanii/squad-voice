package invite

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/netip"
	"sort"
	"sync"
	"time"
)

// Limits and options.
const (
	MaxActive     = 64
	MaxUses       = 15
	MaxExpiry     = 24 * time.Hour
	DefaultExpiry = time.Hour
)

// Errors returned by Manager.
var (
	ErrBadOptions = errors.New("invite: invalid options")
	ErrTooMany    = errors.New("invite: too many active invites")
	ErrNotFound   = errors.New("invite: not found, expired, revoked, or used up")
	ErrReserved   = errors.New("invite: reserved by another device")
)

// Options configure a new invite.
type Options struct {
	Expiry time.Duration // default DefaultExpiry
	Uses   int           // default 1
}

// Info describes an active invite for the UI. It never contains the secret.
type Info struct {
	ID       [8]byte
	Created  time.Time
	Expires  time.Time
	Uses     int
	UsesLeft int
	Reserved bool // a device is waiting on it
}

type entry struct {
	info     Info
	secret   [32]byte
	code     string
	reserved bool
	holder   [32]byte
}

// Manager keeps invites in memory only. Safe for concurrent use.
type Manager struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[[8]byte]*entry
}

// NewManager creates a Manager. now may be nil (time.Now).
func NewManager(now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{now: now, m: map[[8]byte]*entry{}}
}

func (m *Manager) purgeLocked() {
	t := m.now()
	for id, e := range m.m {
		if !t.Before(e.info.Expires) || e.info.UsesLeft <= 0 {
			delete(m.m, id)
		}
	}
}

// Create makes a new invite for the given host and candidates and returns its
// text code. host carries what the invite pins (the forwarder and host keys and
// the room ID); its secret and candidates are filled in here.
func (m *Manager) Create(host Invite, cands []netip.AddrPort, o Options) (string, Info, error) {
	if o.Expiry == 0 {
		o.Expiry = DefaultExpiry
	}
	if o.Uses == 0 {
		o.Uses = 1
	}
	if o.Expiry < 0 || o.Expiry > MaxExpiry || o.Uses < 1 || o.Uses > MaxUses {
		return "", Info{}, ErrBadOptions
	}
	inv := &host
	inv.Candidates = cands
	if _, err := rand.Read(inv.Secret[:]); err != nil {
		return "", Info{}, err
	}
	code, err := inv.Encode()
	if err != nil {
		return "", Info{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
	if len(m.m) >= MaxActive {
		return "", Info{}, ErrTooMany
	}
	t := m.now()
	e := &entry{
		info:   Info{ID: inv.ID(), Created: t, Expires: t.Add(o.Expiry), Uses: o.Uses, UsesLeft: o.Uses},
		secret: inv.Secret,
		code:   code,
	}
	m.m[e.info.ID] = e
	return code, e.info, nil
}

// List returns the active invites, oldest first.
func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
	out := make([]Info, 0, len(m.m))
	for _, e := range m.m {
		i := e.info
		i.Reserved = e.reserved
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Created.Before(out[b].Created) })
	return out
}

// Code returns the text code of an active invite, for copying to the clipboard.
func (m *Manager) Code(id [8]byte) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
	e, ok := m.m[id]
	if !ok {
		return "", false
	}
	return e.code, true
}

// Revoke deletes an invite. It reports whether it existed.
func (m *Manager) Revoke(id [8]byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.m[id]
	delete(m.m, id)
	return ok
}

func (m *Manager) activeLocked(id [8]byte) *entry {
	e, ok := m.m[id]
	if !ok || !m.now().Before(e.info.Expires) || e.info.UsesLeft <= 0 {
		delete(m.m, id)
		return nil
	}
	return e
}

// Peek returns the secret of a valid invite without reserving it. It is used
// for devices that are already approved.
func (m *Manager) Peek(id [8]byte) ([32]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.activeLocked(id)
	if e == nil {
		return [32]byte{}, false
	}
	return e.secret, true
}

// Reserve atomically reserves a valid invite to key and returns its secret.
// Reserving again for the same key succeeds; for another key it fails until
// the holder is released or consumed.
func (m *Manager) Reserve(id [8]byte, key [32]byte) ([32]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.activeLocked(id)
	if e == nil {
		return [32]byte{}, ErrNotFound
	}
	if e.reserved && subtle.ConstantTimeCompare(e.holder[:], key[:]) != 1 {
		return [32]byte{}, ErrReserved
	}
	e.reserved, e.holder = true, key
	return e.secret, nil
}

// Release drops key's reservation without using the invite.
func (m *Manager) Release(id [8]byte, key [32]byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.m[id]; ok && e.reserved && e.holder == key {
		e.reserved = false
	}
}

// Consume spends one use for the reservation held by key. It fails if key
// does not hold the reservation, so a use can never be spent twice.
func (m *Manager) Consume(id [8]byte, key [32]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.m[id]
	if !ok || !e.reserved || e.holder != key || e.info.UsesLeft <= 0 {
		return ErrNotFound
	}
	e.reserved = false
	e.info.UsesLeft--
	if e.info.UsesLeft <= 0 {
		delete(m.m, id)
	}
	return nil
}

// State is one invite as it is carried over a host restart (see
// Manager.Export). It contains the secret, so it may only be stored in an
// encrypted file.
type State struct {
	Code     string    `json:"code"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	Uses     int       `json:"uses"`
	UsesLeft int       `json:"usesLeft"`
	Reserved bool      `json:"reserved"`
	Holder   [32]byte  `json:"holder"`
}

// Export returns the active invites.
func (m *Manager) Export() []State {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
	out := make([]State, 0, len(m.m))
	for _, e := range m.m {
		out = append(out, State{Code: e.code, Created: e.info.Created, Expires: e.info.Expires,
			Uses: e.info.Uses, UsesLeft: e.info.UsesLeft, Reserved: e.reserved, Holder: e.holder})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Created.Before(out[b].Created) })
	return out
}

// Restore loads invites exported before a restart. Entries that are expired,
// used up, malformed, or for another host are dropped; the rest keep their
// secret, expiry, remaining uses and reservation. It returns how many were
// restored.
func (m *Manager) Restore(hostKey [32]byte, states []State) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, st := range states {
		if len(m.m) >= MaxActive {
			break
		}
		inv, err := Decode(st.Code)
		if err != nil || inv.HostKey != hostKey {
			continue
		}
		if st.Uses < 1 || st.Uses > MaxUses || st.UsesLeft < 1 || st.UsesLeft > st.Uses || !m.now().Before(st.Expires) ||
			st.Expires.Sub(st.Created) > MaxExpiry {
			continue
		}
		e := &entry{
			info:   Info{ID: inv.ID(), Created: st.Created, Expires: st.Expires, Uses: st.Uses, UsesLeft: st.UsesLeft},
			secret: inv.Secret, code: st.Code,
		}
		if st.Reserved && st.Holder != ([32]byte{}) {
			e.reserved, e.holder = true, st.Holder
		}
		m.m[e.info.ID] = e
		n++
	}
	return n
}

// ErrExists is returned by Register for an invite that is already active.
var ErrExists = errors.New("invite: already registered")

// Register adds an invite made elsewhere (the owner of a private relay makes
// the secret and the relay only keeps it). The ID is derived from the secret.
// max bounds the number of active invites (0: MaxActive). Registering an
// active invite again changes nothing and returns ErrExists with its info, so a
// retransmitted request is harmless.
func (m *Manager) Register(secret [32]byte, ttl time.Duration, uses, max int) (Info, error) {
	if ttl <= 0 || ttl > MaxExpiry || uses < 1 || uses > MaxUses || secret == ([32]byte{}) {
		return Info{}, ErrBadOptions
	}
	if max <= 0 || max > MaxActive {
		max = MaxActive
	}
	id := ID(secret)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
	if e, ok := m.m[id]; ok {
		return e.info, ErrExists
	}
	if len(m.m) >= max {
		return Info{}, ErrTooMany
	}
	t := m.now()
	e := &entry{info: Info{ID: id, Created: t, Expires: t.Add(ttl), Uses: uses, UsesLeft: uses}, secret: secret}
	m.m[id] = e
	return e.info, nil
}

// Secret is one invite with its secret, as a private relay keeps it on disk.
// It may only be stored in a file only the relay can read.
type Secret struct {
	Secret   [32]byte  `json:"secret"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	Uses     int       `json:"uses"`
	UsesLeft int       `json:"usesLeft"`
}

// ExportSecrets returns the active invites with their secrets, oldest first.
func (m *Manager) ExportSecrets() []Secret {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
	out := make([]Secret, 0, len(m.m))
	for _, e := range m.m {
		out = append(out, Secret{Secret: e.secret, Created: e.info.Created, Expires: e.info.Expires, Uses: e.info.Uses, UsesLeft: e.info.UsesLeft})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Created.Before(out[b].Created) })
	return out
}

// RestoreSecrets loads invites saved with ExportSecrets. It fails on an entry
// that is out of bounds (a damaged file), and drops entries that expired.
func (m *Manager) RestoreSecrets(list []Secret, max int) error {
	if max <= 0 || max > MaxActive {
		max = MaxActive
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, st := range list {
		if st.Secret == ([32]byte{}) || st.Uses < 1 || st.Uses > MaxUses || st.UsesLeft < 1 || st.UsesLeft > st.Uses ||
			st.Expires.Sub(st.Created) > MaxExpiry || st.Expires.Before(st.Created) {
			return errors.New("invite: bad saved invite")
		}
		if !m.now().Before(st.Expires) {
			continue
		}
		if len(m.m) >= max {
			return ErrTooMany
		}
		id := ID(st.Secret)
		m.m[id] = &entry{info: Info{ID: id, Created: st.Created, Expires: st.Expires, Uses: st.Uses, UsesLeft: st.UsesLeft}, secret: st.Secret}
	}
	return nil
}

// Active reports whether the invite exists and is usable (not expired, used up
// or revoked), without reserving it.
func (m *Manager) Active(id [8]byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked(id) != nil
}
