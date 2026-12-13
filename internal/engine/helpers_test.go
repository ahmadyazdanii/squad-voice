package engine

import "squadvoice/internal/proto"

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
