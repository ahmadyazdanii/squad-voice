package udpsock

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// Header bytes added below the UDP payload on the wire.
const (
	// OverheadIPv4 is the IPv4 header (20) plus the UDP header (8).
	OverheadIPv4 = 28
	// OverheadIPv6 is the IPv6 header (40) plus the UDP header (8).
	OverheadIPv6 = 48
)

// Overhead returns the bytes IP and UDP add to a datagram sent to or received
// from a. Link-layer framing is not counted.
func Overhead(a netip.Addr) int {
	if a.Unmap().Is4() {
		return OverheadIPv4
	}
	return OverheadIPv6
}

const (
	rateWindow    = 2 * time.Second
	sampleSpacing = 250 * time.Millisecond
	maxSamples    = int(rateWindow/sampleSpacing) + 2
)

type sample struct {
	t        time.Time
	up, down uint64
}

// Meter counts the bytes a process sends and receives on the network: the UDP
// payload plus the IP and UDP headers. Traffic with a loopback address is not
// counted, so the host's own client does not show up as network use.
//
// Sent and Received are atomic, allocate nothing and are safe on any
// goroutine. All methods accept a nil *Meter and then do nothing.
type Meter struct {
	up, down atomic.Uint64

	mu      sync.Mutex
	samples [maxSamples]sample
	n       int
	rateUp  float64
	rateDn  float64
}

// Sent counts a datagram of payload bytes sent to to.
func (m *Meter) Sent(to netip.Addr, payload int) {
	if m == nil || payload < 0 {
		return
	}
	if a := to.Unmap(); a.IsLoopback() {
		return
	}
	m.up.Add(uint64(payload + Overhead(to)))
}

// Received counts a datagram of payload bytes received from from.
func (m *Meter) Received(from netip.Addr, payload int) {
	if m == nil || payload < 0 {
		return
	}
	if a := from.Unmap(); a.IsLoopback() {
		return
	}
	m.down.Add(uint64(payload + Overhead(from)))
}

// Totals returns the bytes sent and received since the meter was created.
func (m *Meter) Totals() (up, down uint64) {
	if m == nil {
		return 0, 0
	}
	return m.up.Load(), m.down.Load()
}

// Rates returns the send and receive rates in kbit/s, averaged over about the
// last 2 s. It samples the counters when called at least 250 ms after the last
// sample, so callers that poll (the UI does while it shows the rate) get a
// moving average; after a pause longer than the window it starts over and
// reports zero until the next sample.
func (m *Meter) Rates(now time.Time) (upKbps, downKbps float64) {
	if m == nil {
		return 0, 0
	}
	cur := sample{t: now, up: m.up.Load(), down: m.down.Load()}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.n > 0 && now.Sub(m.samples[m.n-1].t) > 2*rateWindow {
		m.n, m.rateUp, m.rateDn = 0, 0, 0
	}
	if m.n == 0 || now.Sub(m.samples[m.n-1].t) >= sampleSpacing {
		if m.n == len(m.samples) {
			copy(m.samples[:], m.samples[1:])
			m.n--
		}
		m.samples[m.n] = cur
		m.n++
		// Drop what fell out of the window, keeping at least two samples.
		drop := 0
		for drop < m.n-2 && now.Sub(m.samples[drop].t) > rateWindow {
			drop++
		}
		if drop > 0 {
			copy(m.samples[:], m.samples[drop:m.n])
			m.n -= drop
		}
		if dt := now.Sub(m.samples[0].t).Seconds(); m.n >= 2 && dt > 0 {
			m.rateUp = float64(cur.up-m.samples[0].up) * 8 / 1000 / dt
			m.rateDn = float64(cur.down-m.samples[0].down) * 8 / 1000 / dt
		}
	}
	return m.rateUp, m.rateDn
}
