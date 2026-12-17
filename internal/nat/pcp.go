package nat

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// Port Control Protocol (RFC 6887), only the MAP opcode for UDP.

const (
	pcpVersion  = 2
	pcpOpMap    = 1
	pcpProtoUDP = 17
	pcpMapLen   = 60 // 24-byte header + 36-byte MAP body
	pcpMaxLen   = 1100

	pcpOK            = 0
	pcpUnsuppVersion = 1
	pcpNoResources   = 7
	pcpCannotExt     = 10
)

// errBadExternal means a gateway named an external address no host can have.
var errBadExternal = errors.New("gateway reported an implausible external address")

var (
	errPCPUnsupp = errors.New("pcp: unsupported version")
	errPCPShort  = errors.New("pcp: malformed answer")
)

// pcpError is a refusal by the gateway.
type pcpError struct{ code byte }

func (e pcpError) Error() string { return fmt.Sprintf("pcp: gateway refused (code %d)", e.code) }

type pcpAnswer struct {
	Code     byte
	Lifetime uint32
	Epoch    uint32
	Nonce    [12]byte
	Proto    byte
	Internal uint16
	External uint16
	ExtIP    netip.Addr
}

func v4in6(a netip.Addr) [16]byte {
	if a.Is4() || a.Is4In6() {
		b := a.Unmap().As4()
		return [16]byte{10: 0xff, 11: 0xff, 12: b[0], 13: b[1], 14: b[2], 15: b[3]}
	}
	if a.IsValid() {
		return a.As16()
	}
	return [16]byte{}
}

func buildPCPMap(local netip.Addr, nonce [12]byte, internal, suggested uint16, lifetime uint32) []byte {
	b := make([]byte, pcpMapLen)
	b[0] = pcpVersion
	b[1] = pcpOpMap // R bit clear: request
	binary.BigEndian.PutUint32(b[4:], lifetime)
	ip := v4in6(local)
	copy(b[8:24], ip[:])
	copy(b[24:36], nonce[:])
	b[36] = pcpProtoUDP
	binary.BigEndian.PutUint16(b[40:], internal)
	binary.BigEndian.PutUint16(b[42:], suggested)
	// Suggested external address: all zero (any), as an IPv4-mapped zero is
	// not what the RFC asks for.
	return b
}

// parsePCPMap is strict about lengths: a PCP answer is a multiple of 4 bytes,
// at most 1100, and a MAP answer has its full 60 bytes.
func parsePCPMap(b []byte) (pcpAnswer, error) {
	var a pcpAnswer
	if len(b) < 4 || len(b) > pcpMaxLen || len(b)%4 != 0 {
		return a, errPCPShort
	}
	if b[1]&0x80 == 0 {
		return a, errPCPShort // a request, not an answer
	}
	// A NAT-PMP-only gateway answers a PCP request in its own format.
	if b[0] == 0 && binary.BigEndian.Uint16(b[2:4]) == pcpUnsuppVersion {
		return a, errPCPUnsupp
	}
	if b[0] != pcpVersion {
		return a, errPCPShort
	}
	if b[1]&0x7f != pcpOpMap {
		return a, errPCPShort
	}
	if len(b) < 24 {
		return a, errPCPShort
	}
	a.Code = b[3]
	if a.Code == pcpUnsuppVersion {
		return a, errPCPUnsupp
	}
	if len(b) < pcpMapLen {
		return a, errPCPShort
	}
	a.Lifetime = binary.BigEndian.Uint32(b[4:])
	a.Epoch = binary.BigEndian.Uint32(b[8:])
	copy(a.Nonce[:], b[24:36])
	a.Proto = b[36]
	a.Internal = binary.BigEndian.Uint16(b[40:])
	a.External = binary.BigEndian.Uint16(b[42:])
	var ip [16]byte
	copy(ip[:], b[44:60])
	a.ExtIP = netip.AddrFrom16(ip).Unmap()
	return a, nil
}

type pcpMapping struct {
	gw       Gateway
	nonce    [12]byte
	internal uint16
	ext      uint16
	extIP    netip.Addr
	tm       Timing
	desc     Entry
}

func (p *pcpMapping) method() Method { return MethodPCP }

func (p *pcpMapping) external() (netip.Addr, uint16) { return p.extIP, p.ext }

// request does one MAP exchange. The answer must come from the gateway, carry
// our nonce, protocol and internal port; anything else is ignored.
func (p *pcpMapping) request(ctx context.Context, suggested uint16, lifetime uint32) (pcpAnswer, error) {
	req := buildPCPMap(p.gw.Local, p.nonce, p.internal, suggested, lifetime)
	var got pcpAnswer
	var perr error
	_, err := exchange(ctx, p.gw, p.tm, req, func(b []byte) bool {
		a, err := parsePCPMap(b)
		if errors.Is(err, errPCPUnsupp) {
			perr = err
			return true
		}
		if err != nil || a.Nonce != p.nonce || a.Proto != pcpProtoUDP || a.Internal != p.internal {
			return false
		}
		got = a
		return true
	})
	if err != nil {
		return got, err
	}
	if perr != nil {
		return got, perr
	}
	if got.Code != pcpOK {
		return got, pcpError{got.Code}
	}
	return got, nil
}

func (p *pcpMapping) apply(a pcpAnswer) time.Duration {
	p.ext, p.extIP = a.External, a.ExtIP
	p.desc.ExternalPort = a.External
	return time.Duration(a.Lifetime) * time.Second
}

func (p *pcpMapping) renew(ctx context.Context) (time.Duration, error) {
	a, err := p.request(ctx, p.ext, uint32(p.tm.Lease/time.Second))
	if err != nil {
		return 0, err
	}
	if a.Lifetime == 0 {
		return 0, errors.New("pcp: gateway gave no lifetime")
	}
	if !plausibleExternal(a.ExtIP) {
		return 0, errBadExternal
	}
	return p.apply(a), nil
}

func (p *pcpMapping) remove(ctx context.Context) error {
	one := p.tm
	one.UDPTries = 1
	one.UDPFirst = min(p.tm.UDPFirst*2, time.Second)
	q := *p
	q.tm = one
	_, err := q.request(ctx, p.ext, 0)
	return err
}

func (p *pcpMapping) entry() Entry { return p.desc }

// tryPCP asks the gateway for a mapping. errPCPUnsupp says it speaks no PCP
// (the caller then tries NAT-PMP); ErrNoAnswer says it did not answer.
func tryPCP(ctx context.Context, cfg MapConfig, gw Gateway, internal uint16) (active, time.Duration, error) {
	var p pcpMapping
	if _, err := rand.Read(p.nonce[:]); err != nil {
		return nil, 0, err
	}
	p.gw, p.internal, p.tm = gw, internal, cfg.Timing
	p.desc = Entry{Method: string(MethodPCP), Control: gw.Addr.Unmap().String(), Proto: "UDP",
		InternalPort: internal, InternalAddr: gw.Local.Unmap().String(), Nonce: hex.EncodeToString(p.nonce[:])}
	suggested := internal
	// Written before the request: if we crash after the gateway said yes, the
	// next start knows the nonce to delete it with.
	p.desc.ExternalPort = suggested
	_ = cfg.store().Put(p.desc)
	var a pcpAnswer
	var err error
	for try := 0; try < 2; try++ {
		a, err = p.request(ctx, suggested, uint32(p.tm.Lease/time.Second))
		var pe pcpError
		if errors.As(err, &pe) && (pe.code == pcpCannotExt || pe.code == pcpNoResources) && suggested != 0 {
			suggested = 0 // let the gateway pick
			continue
		}
		break
	}
	if err != nil {
		// The record stays when nobody answered (the request may have arrived) or
		// the call was cancelled; only an answer that said no clears it.
		if ctx.Err() == nil && !errors.Is(err, ErrNoAnswer) {
			cfg.store().Remove(p.desc)
		}
		if errors.Is(err, errPCPUnsupp) {
			return nil, 0, errPCPUnsupp
		}
		return nil, 0, err
	}
	if a.Lifetime == 0 {
		cfg.store().Remove(p.desc)
		return nil, 0, errors.New("pcp: gateway gave no lifetime")
	}
	if !plausibleExternal(a.ExtIP) {
		p.dropBogus(ctx, cfg)
		return nil, 0, errBadExternal
	}
	oldExt := p.desc
	lease := p.apply(a)
	if oldExt.ExternalPort != p.desc.ExternalPort {
		cfg.store().Remove(oldExt)
		_ = cfg.store().Put(p.desc)
	}
	return &p, lease, nil
}

// removeStalePCP deletes a mapping of an earlier run, using its nonce: the
// gateway only honours that for the client that made it.
func removeStalePCP(ctx context.Context, cfg MapConfig, gw Gateway, e Entry) error {
	nonce, err := hex.DecodeString(e.Nonce)
	if err != nil || len(nonce) != 12 {
		return errors.New("pcp: bad stored nonce")
	}
	p := &pcpMapping{gw: gw, internal: e.InternalPort, ext: e.ExternalPort, tm: cfg.Timing}
	copy(p.nonce[:], nonce)
	p.tm.UDPTries = 2
	_, err = p.request(ctx, e.ExternalPort, 0)
	var pe pcpError
	if errors.As(err, &pe) {
		return nil // refused or already gone: nothing of ours is left to delete
	}
	return err
}

// dropBogus undoes a mapping whose answer named an impossible external
// address; the record is forgotten only when the gateway confirmed the delete.
func (p *pcpMapping) dropBogus(ctx context.Context, cfg MapConfig) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Timing.OpTimeout)
	defer cancel()
	if p.remove(rctx) == nil {
		cfg.store().Remove(p.desc)
	}
}
