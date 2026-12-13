// Package resume stores the short-lived state that lets SquadVoice restart
// for an update without ending the call. The file is encrypted with DPAPI for
// the current Windows user, expires after a few minutes, is bound to a random
// token passed on the new process's command line, and is deleted when read.
package resume

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/identity"
)

// Kinds of resume file.
const (
	KindGuest = "guest" // payload: GuestState
	KindHost  = "host"  // payload: the server resume state
)

// TTLs. A guest rejoins quickly; a host has more to restore.
const (
	GuestTTL = 2 * time.Minute
	HostTTL  = 3 * time.Minute
)

const (
	fileName = "resume.bin"
	purpose  = "update resume"
	maxSize  = 1 << 20
)

// Errors. Callers treat all of them as "start normally".
var (
	ErrNone    = errors.New("resume: no resume state")
	ErrInvalid = errors.New("resume: state is invalid or expired")
)

// GuestState is what a guest needs to rejoin.
type GuestState struct {
	RoomID string `json:"roomId"` // hex host key of the saved room
	// Self is the user's own call state (see SelfState); absent in files
	// written by older versions, which means nothing to restore.
	Self json.RawMessage `json:"self,omitempty"`
}

type envelope struct {
	Version int             `json:"v"`
	Kind    string          `json:"kind"`
	Token   string          `json:"token"`
	Created int64           `json:"created"` // unix seconds
	Expires int64           `json:"expires"`
	Payload json.RawMessage `json:"payload"`
}

// Path is the resume file inside dir.
func Path(dir string) string { return filepath.Join(dir, fileName) }

// NewToken returns a random token for the command line of the new process.
func NewToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Save writes the encrypted resume file.
func Save(dir, kind, token string, ttl time.Duration, payload any) error {
	return save(dir, kind, token, ttl, payload, time.Now())
}

func save(dir, kind, token string, ttl time.Duration, payload any, now time.Time) error {
	p, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	b, err := json.Marshal(envelope{Version: 1, Kind: kind, Token: token,
		Created: now.Unix(), Expires: now.Add(ttl).Unix(), Payload: p})
	if err != nil {
		return err
	}
	blob, err := identity.Protect(purpose, b)
	clear(b)
	if err != nil {
		return err
	}
	return atomicfile.Write(Path(dir), blob, 0o600)
}

// Load reads the resume file, deletes it (always, even when invalid or
// expired), and returns its payload if the file is genuine, unexpired, of the
// wanted kind and carries token. The file is deleted before it is trusted, so
// it can never be used twice; if it cannot be deleted it is refused.
func Load(dir, kind, token string, out any) error { return load(dir, kind, token, out, time.Now()) }

func load(dir, kind, token string, out any, now time.Time) error {
	got, raw, err := loadAny(dir, token, now)
	if err != nil {
		return err
	}
	if got != kind || json.Unmarshal(raw, out) != nil {
		return ErrInvalid
	}
	return nil
}

// LoadAny is Load for a caller that does not know the kind yet: it returns
// the kind and the raw payload. The same checks and the same deletion apply.
func LoadAny(dir, token string) (kind string, payload json.RawMessage, err error) {
	return loadAny(dir, token, time.Now())
}

func loadAny(dir, token string, now time.Time) (string, json.RawMessage, error) {
	path := Path(dir)
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, ErrNone
	}
	if err != nil || st.Size() > maxSize {
		_ = os.Remove(path)
		return "", nil, ErrInvalid
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return "", nil, ErrInvalid
	}
	if err := os.Remove(path); err != nil {
		return "", nil, ErrInvalid
	}
	plain, err := identity.Unprotect(purpose, blob)
	if err != nil {
		return "", nil, ErrInvalid
	}
	defer clear(plain)
	var env envelope
	if json.Unmarshal(plain, &env) != nil || env.Version != 1 || env.Kind == "" {
		return "", nil, ErrInvalid
	}
	if subtle.ConstantTimeCompare([]byte(env.Token), []byte(token)) != 1 || token == "" {
		return "", nil, ErrInvalid
	}
	// Expired, or made in the future (clock changed): refuse.
	if now.Unix() > env.Expires || env.Created > now.Add(time.Minute).Unix() || env.Expires-env.Created > int64((10*time.Minute)/time.Second) {
		return "", nil, ErrInvalid
	}
	return env.Kind, env.Payload, nil
}

// Remove deletes the resume file, if any.
func Remove(dir string) { _ = os.Remove(Path(dir)) }

// Sweep deletes a resume file that is older than its TTL could allow; called
// at every normal start so a stale file never lingers.
func Sweep(dir string) {
	if st, err := os.Stat(Path(dir)); err == nil && time.Since(st.ModTime()) > 10*time.Minute {
		Remove(dir)
	}
}
