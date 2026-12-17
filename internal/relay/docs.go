package relay

import (
	"crypto/ed25519"
	"fmt"

	"squadvoice/internal/e2e"
	"squadvoice/internal/server"
)

// Crypto is the server.RelayCrypto of a relay: it checks the owner's
// signatures with internal/e2e. It sees only public documents; a relay holds no
// content key, and the forwarder package does not link internal/e2e at all.
type Crypto struct{}

// VerifyBinding implements server.RelayCrypto.
func (Crypto) VerifyBinding(x25519, ed [32]byte, binding []byte) bool {
	return e2e.VerifyBinding(e2e.PublicIdentity{X25519: x25519, Ed25519: append(ed25519.PublicKey(nil), ed[:]...)}, binding)
}

// NewDocs implements server.RelayCrypto.
func (Crypto) NewDocs(owner server.OwnerRecord, registry, rules []byte) (server.OwnerDocs, error) {
	id := e2e.PublicIdentity{X25519: owner.X25519, Ed25519: append(ed25519.PublicKey(nil), owner.Ed25519[:]...)}
	room := e2e.RoomID(owner.Room)
	d := &docs{id: id, room: room, reg: e2e.NewRegistryTracker(room, id), rules: e2e.NewRulesTracker(room, id)}
	if registry != nil {
		if _, err := d.reg.Accept(registry); err != nil {
			return nil, fmt.Errorf("the saved registry does not verify under the owner key: %w", err)
		}
	}
	if rules != nil {
		if _, err := d.rules.Accept(rules); err != nil {
			return nil, fmt.Errorf("the saved rules do not verify under the owner key: %w", err)
		}
	}
	return d, nil
}

type docs struct {
	id    e2e.PublicIdentity
	room  e2e.RoomID
	reg   *e2e.RegistryTracker
	rules *e2e.RulesTracker
}

func registryInfo(r *e2e.Registry) server.RegistryInfo {
	info := server.RegistryInfo{Room: r.Room, Version: r.Version, MinPass: r.MinPass, Entries: make([]server.RegistryEntryInfo, 0, len(r.Entries))}
	for _, e := range r.Entries {
		info.Entries = append(info.Entries, server.RegistryEntryInfo{X25519: e.Identity.X25519, Flags: e.Flags})
	}
	for _, id := range r.Ended {
		info.Ended = append(info.Ended, id)
	}
	return info
}

func (d *docs) CheckRegistry(b []byte) (server.RegistryInfo, error) {
	r, err := e2e.ParseSignedRegistry(b, d.id)
	if err != nil {
		return server.RegistryInfo{}, err
	}
	if r.Room != d.room {
		return server.RegistryInfo{}, e2e.ErrWrongRoom
	}
	if r.Version == 0 || r.Version <= d.reg.Version() {
		return server.RegistryInfo{}, e2e.ErrVersionStale
	}
	return registryInfo(r), nil
}

func (d *docs) CommitRegistry(b []byte) error { _, err := d.reg.Accept(b); return err }

func (d *docs) CheckRules(b []byte) (server.RulesInfo, error) {
	r, err := e2e.ParseSignedRules(b, d.id)
	if err != nil {
		return server.RulesInfo{}, err
	}
	if r.Room != d.room {
		return server.RulesInfo{}, e2e.ErrWrongRoom
	}
	if r.Version == 0 || r.Version <= d.rules.Version() {
		return server.RulesInfo{}, e2e.ErrVersionStale
	}
	return rulesInfo(r), nil
}

func rulesInfo(r *e2e.Rules) server.RulesInfo {
	return server.RulesInfo{Room: r.Room, Version: r.Version, Share: uint8(r.Share), Music: uint8(r.Music),
		VideoLimitKbps: r.VideoLimitKbps, Locked: r.Locked}
}

func (d *docs) CommitRules(b []byte) error { _, err := d.rules.Accept(b); return err }

func (d *docs) CurrentRegistry() (server.RegistryInfo, bool) {
	if r := d.reg.Current(); r != nil {
		return registryInfo(r), true
	}
	return server.RegistryInfo{}, false
}

func (d *docs) CurrentRules() (server.RulesInfo, bool) {
	if r := d.rules.Current(); r != nil {
		return rulesInfo(r), true
	}
	return server.RulesInfo{}, false
}

func (d *docs) VerifyPass(b []byte) (server.PassInfo, error) {
	p, err := e2e.VerifyGuestPass(b, d.room, d.id.Ed25519)
	if err != nil {
		return server.PassInfo{}, err
	}
	return server.PassInfo{Room: p.Room, ID: p.ID, GuestX25519: p.Guest.X25519, Issue: p.Issue}, nil
}

// OwnerIdentity returns the owner's public identity.
func OwnerIdentity(o *server.OwnerRecord) e2e.PublicIdentity {
	return e2e.PublicIdentity{X25519: o.X25519, Ed25519: append(ed25519.PublicKey(nil), o.Ed25519[:]...)}
}
