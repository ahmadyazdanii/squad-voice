package nat

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// NAT-PMP (RFC 6886), the UDP mapping and the external address request.

const (
	pmpOpAddr     = 0
	pmpOpMapUDP   = 1
	pmpAddrLen    = 12
	pmpMapLen     = 16
	pmpUnsuppVers = 1
)

var errPMPShort = errors.New("natpmp: malformed answer")

// pmpError is a refusal by the gateway.
type pmpError struct{ code uint16 }

func (e pmpError) Error() string { return fmt.Sprintf("natpmp: gateway refused (code %d)", e.code) }

func buildPMPAddr() []byte { return []byte{0, pmpOpAddr} }

func buildPMPMap(internal, suggested uint16, lifetime uint32) []byte {
	b := make([]byte, 12)
	b[1] = pmpOpMapUDP
	binary.BigEndian.PutUint16(b[4:], internal)
	binary.BigEndian.PutUint16(b[6:], suggested)
	binary.BigEndian.PutUint32(b[8:], lifetime)
	return b
}

// parsePMPAddr parses the answer to the external address request.
func parsePMPAddr(b []byte) (netip.Addr, uint16, error) {
	if len(b) != pmpAddrLen || b[0] != 0 || b[1] != 128+pmpOpAddr {
		return netip.Addr{}, 0, errPMPShort
	}
	code := binary.BigEndian.Uint16(b[2:])
	if code != 0 {
		return netip.Addr{}, code, pmpError{code}
	}
	return netip.AddrFrom4([4]byte(b[8:12])), 0, nil
}

type pmpAnswer struct {
	Code     uint16
	Internal uint16
	External uint16
	Lifetime uint32
}

// parsePMPMap parses the answer to a UDP mapping request.
func parsePMPMap(b []byte) (pmpAnswer, error) {
	var a pmpAnswer
	if len(b) < 4 || b[0] != 0 {
		return a, errPMPShort
	}
	if b[1] != 128+pmpOpMapUDP {
		return a, errPMPShort
	}
	a.Code = binary.BigEndian.Uint16(b[2:])
	if a.Code != 0 && len(b) == 8 {
		return a, nil // some gateways cut an error answer short
	}
	if len(b) != pmpMapLen {
		return a, errPMPShort
	}
	a.Internal = binary.BigEndian.Uint16(b[8:])
	a.External = binary.BigEndian.Uint16(b[10:])
	a.Lifetime = binary.BigEndian.Uint32(b[12:])
	return a, nil
}

type pmpMapping struct {
	gw       Gateway
	internal uint16
	ext      uint16
	extIP    netip.Addr
	tm       Timing
	desc     Entry
}

func (p *pmpMapping) method() Method { return MethodNATPMP }

func (p *pmpMapping) external() (netip.Addr, uint16) { return p.extIP, p.ext }

func pmpExchange(ctx context.Context, gw Gateway, tm Timing, req []byte, internal uint16, op byte) ([]byte, error) {
	return exchange(ctx, gw, tm, req, func(b []byte) bool {
		if len(b) < 4 || b[0] != 0 || b[1] != 128+op {
			return false
		}
		if op == pmpOpMapUDP {
			a, err := parsePMPMap(b)
			return err == nil && (a.Code != 0 || a.Internal == internal)
		}
		_, _, err := parsePMPAddr(b)
		var pe pmpError
		return err == nil || errors.As(err, &pe)
	})
}

func (p *pmpMapping) request(ctx context.Context, suggested uint16, lifetime uint32) (pmpAnswer, error) {
	raw, err := pmpExchange(ctx, p.gw, p.tm, buildPMPMap(p.internal, suggested, lifetime), p.internal, pmpOpMapUDP)
	if err != nil {
		return pmpAnswer{}, err
	}
	a, err := parsePMPMap(raw)
	if err != nil {
		return a, err
	}
	if a.Code != 0 {
		return a, pmpError{a.Code}
	}
	return a, nil
}

func (p *pmpMapping) renew(ctx context.Context) (time.Duration, error) {
	a, err := p.request(ctx, p.ext, uint32(p.tm.Lease/time.Second))
	if err != nil {
		return 0, err
	}
	if a.Lifetime == 0 {
		return 0, errors.New("natpmp: gateway gave no lifetime")
	}
	p.ext, p.desc.ExternalPort = a.External, a.External
	// The provider may have given the router another address since.
	if raw, err := pmpExchange(ctx, p.gw, p.tm, buildPMPAddr(), 0, pmpOpAddr); err == nil {
		if ip, _, err := parsePMPAddr(raw); err == nil && plausibleExternal(ip) {
			p.extIP = ip
		}
	}
	return time.Duration(a.Lifetime) * time.Second, nil
}

func (p *pmpMapping) remove(ctx context.Context) error {
	q := *p
	q.tm.UDPTries = 1
	q.tm.UDPFirst = min(p.tm.UDPFirst*2, time.Second)
	// RFC 6886 3.4: lifetime 0 and external port 0 delete the mapping of this
	// client for that internal port.
	_, err := q.request(ctx, 0, 0)
	return err
}

func (p *pmpMapping) entry() Entry { return p.desc }

// tryNATPMP maps through NAT-PMP. The external address is asked first.
func tryNATPMP(ctx context.Context, cfg MapConfig, gw Gateway, internal uint16) (active, time.Duration, error) {
	raw, err := pmpExchange(ctx, gw, cfg.Timing, buildPMPAddr(), 0, pmpOpAddr)
	if err != nil {
		return nil, 0, err
	}
	ip, _, err := parsePMPAddr(raw)
	if err != nil {
		return nil, 0, err
	}
	if !plausibleExternal(ip) {
		return nil, 0, errBadExternal
	}
	p := &pmpMapping{gw: gw, internal: internal, extIP: ip, tm: cfg.Timing}
	p.desc = Entry{Method: string(MethodNATPMP), Control: gw.Addr.Unmap().String(), Proto: "UDP",
		InternalPort: internal, InternalAddr: gw.Local.Unmap().String(), ExternalPort: internal}
	_ = cfg.store().Put(p.desc)
	a, err := p.request(ctx, internal, uint32(p.tm.Lease/time.Second))
	if err != nil {
		// As for PCP: silence and cancellation keep the record.
		if ctx.Err() == nil && !errors.Is(err, ErrNoAnswer) {
			cfg.store().Remove(p.desc)
		}
		return nil, 0, err
	}
	if a.Lifetime == 0 {
		cfg.store().Remove(p.desc)
		return nil, 0, errors.New("natpmp: gateway gave no lifetime")
	}
	if a.External != internal {
		cfg.store().Remove(p.desc)
		p.desc.ExternalPort = a.External
		_ = cfg.store().Put(p.desc)
	}
	p.ext = a.External
	return p, time.Duration(a.Lifetime) * time.Second, nil
}

// removeStalePMP deletes the NAT-PMP mapping of this PC for an internal port.
// NAT-PMP identifies mappings by client address and internal port, so this can
// only remove a mapping made from this PC.
func removeStalePMP(ctx context.Context, cfg MapConfig, gw Gateway, e Entry) error {
	p := &pmpMapping{gw: gw, internal: e.InternalPort, tm: cfg.Timing}
	p.tm.UDPTries = 2
	_, err := p.request(ctx, 0, 0)
	var pe pmpError
	if errors.As(err, &pe) {
		return nil
	}
	return err
}
