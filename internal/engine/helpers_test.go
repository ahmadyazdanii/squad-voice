package engine

import (
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
)

type protoEntry = proto.RosterEntry

func freshKey() (proto.Keypair, error) { return proto.GenerateKeypair() }

func (e *Engine) hostKeyForTest() [32]byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hostKey
}

func (e *Engine) identKey() [32]byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ident.X25519.Public
}

// firstMembers are the remembered members of the first room.
func (e *Engine) firstMembers() *members.Store {
	r, err := e.homes.First()
	if err != nil {
		panic(err)
	}
	return r.Members()
}

// localDocs are the documents of the room hosted on this PC.
func (e *Engine) localDocs() *hostdocs.Docs {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lh.docs
}

// pinOf is the signing key the room on this PC pinned for a device.
func (e *Engine) pinOf(key [32]byte) []byte {
	e.mu.Lock()
	lh := e.lh
	e.mu.Unlock()
	lh.pinMu.Lock()
	defer lh.pinMu.Unlock()
	return lh.pins[key]
}

// firstRoomID is the room ID of the first room.
func (e *Engine) firstRoomID() e2e.RoomID {
	r, err := e.homes.First()
	if err != nil {
		panic(err)
	}
	return r.ID()
}
