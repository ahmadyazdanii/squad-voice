package ui

import (
	"errors"
	"net/netip"
	"sync"

	"squadvoice/internal/engine"
)

// relayFake is the relay part of the fake backend: a list of saved relays that
// the actions change, and a log of what was asked. The addresses, codes and
// names in the tests are made up.
type relayFake struct {
	rmu       sync.Mutex
	relays    []engine.RelayView
	claimErr  error
	claimGate chan struct{} // when set, ClaimRelay waits until it is closed
	claimed   []claimCall
	hostErr   error
}

type claimCall struct{ addr, code, label string }

func (f *relayFake) Relays() []engine.RelayView {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]engine.RelayView(nil), f.relays...)
}

func (f *relayFake) ClaimRelay(addr, code, label string) (engine.RelayView, error) {
	f.rmu.Lock()
	gate, err := f.claimGate, f.claimErr
	f.claimed = append(f.claimed, claimCall{addr, code, label})
	f.rmu.Unlock()
	if gate != nil {
		<-gate
	}
	if err != nil {
		return engine.RelayView{}, err
	}
	if label == "" {
		label = "Relay AB12CD"
	}
	v := engine.RelayView{ID: "r-" + label, Label: label, Address: addr}
	f.rmu.Lock()
	f.relays = append(f.relays, v)
	f.rmu.Unlock()
	return v, nil
}

func (f *relayFake) claims() []claimCall {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]claimCall(nil), f.claimed...)
}

func (f *relayFake) edit(id string, fn func(*engine.RelayView)) error {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	for i := range f.relays {
		if f.relays[i].ID == id {
			fn(&f.relays[i])
			return nil
		}
	}
	return engine.ErrNoRelay
}

func (f *relayFake) ForgetRelay(id string) error {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	for i := range f.relays {
		if f.relays[i].ID == id {
			if f.relays[i].Hosting {
				return engine.ErrBusy
			}
			f.relays = append(f.relays[:i], f.relays[i+1:]...)
			return nil
		}
	}
	return engine.ErrNoRelay
}

func (f *relayFake) SetRelayLabel(id, label string) error {
	return f.edit(id, func(r *engine.RelayView) { r.Label = label })
}

func (f *relayFake) AnnounceRelayMove(id string) error {
	f.rmu.Lock()
	for i := range f.relays {
		f.relays[i].Announcing = false
	}
	f.rmu.Unlock()
	return f.edit(id, func(r *engine.RelayView) { r.Announcing = true })
}

func (f *relayFake) StopRelayMove(id string) error {
	return f.edit(id, func(r *engine.RelayView) { r.Announcing = false })
}

var errFake = errors.New("fake failure")

func mustAP(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }
