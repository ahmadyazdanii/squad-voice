package hostroom

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"squadvoice/internal/atomicfile"
)

// UndoFile is the list of approvals from outside a room that are not confirmed
// (docs/14, 14.13). It exists only while there is such an approval.
const UndoFile = "approvals.json"

const maxUndoFile = 64 << 10

// Undo is one approval of this room that must be taken back unless it is removed
// from the list first: it is written before anything is signed for the person.
type Undo struct {
	Relay  [32]byte // the relay the approval was made on
	Device [32]byte // the person's device key
	// Once: a guest pass (else the person was to be remembered).
	Once bool
	// Was: the person was a remembered member before, and stays one.
	Was bool
	// Version is the first registry version without the approval. 0: the room's
	// own files have not been put back yet.
	Version uint32
}

type undoEntry struct {
	Relay   string `json:"relay"`
	Device  string `json:"device"`
	Once    bool   `json:"once,omitempty"`
	Was     bool   `json:"was,omitempty"`
	Version uint32 `json:"version,omitempty"`
}

type undoFile struct {
	Version int         `json:"version"`
	Undos   []undoEntry `json:"undos"`
}

// Undos returns the unconfirmed approvals. A file that cannot be read is an
// error: then nobody knows whom to take back.
func (r *Room) Undos() ([]Undo, error) {
	r.undoMu.Lock()
	defer r.undoMu.Unlock()
	if r.dir == "" {
		return slices.Clone(r.undos), nil
	}
	data, err := os.ReadFile(filepath.Join(r.dir, UndoFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	bad := &DamagedError{Room: r.ID(), File: UndoFile}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f undoFile
	if len(data) > maxUndoFile || dec.Decode(&f) != nil || f.Version != 1 {
		return nil, bad
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, bad
	}
	var out []Undo
	for _, e := range f.Undos {
		u := Undo{Once: e.Once, Was: e.Was, Version: e.Version}
		relay, err1 := hex.DecodeString(e.Relay)
		device, err2 := hex.DecodeString(e.Device)
		if err1 != nil || err2 != nil || len(relay) != 32 || len(device) != 32 {
			return nil, bad
		}
		copy(u.Relay[:], relay)
		copy(u.Device[:], device)
		out = append(out, u)
	}
	return out, nil
}

// SetUndos stores the unconfirmed approvals (none: the file goes).
func (r *Room) SetUndos(undos []Undo) error {
	r.undoMu.Lock()
	defer r.undoMu.Unlock()
	if r.dir == "" {
		r.undos = slices.Clone(undos)
		return nil
	}
	path := filepath.Join(r.dir, UndoFile)
	if len(undos) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return atomicfile.SyncDir(r.dir)
	}
	f := undoFile{Version: 1}
	for _, u := range undos {
		f.Undos = append(f.Undos, undoEntry{Relay: hex.EncodeToString(u.Relay[:]), Device: hex.EncodeToString(u.Device[:]),
			Once: u.Once, Was: u.Was, Version: u.Version})
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}
