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
	vup, vdn uint64
	mup, mdn uint64
}

// Rates are the smoothed send and receive rates in kbit/s: of all traffic,
// and of its screen share video and music player parts.
type Rates struct {
	Up, Down           float64
	VideoUp, VideoDown float64
	MusicUp, MusicDown float64
}

// Meter counts the bytes a process sends and receives on the network: the UDP
// payload plus the IP and UDP headers. Traffic with a loopback address is not
// counted, so the host's own client does not show up as network use.
//
// Sent and Received are atomic, allocate nothing and are safe on any
// goroutine. All methods accept a nil *Meter and then do nothing.
type Meter struct {
	up, down atomic.Uint64
	// vup and vdn are the screen share video part of up and down. They are
	// only ever raised for bytes that Sent or Received counted already, so
	// they never exceed the totals.
	vup, vdn atomic.Uint64
	// mup and mdn are the music player part, counted the same way.
	mup, mdn atomic.Uint64

	mu      sync.Mutex
	samples [maxSamples]sample
	n       int
	rates   Rates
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

// VideoSent marks a datagram of payload bytes sent to to, already counted by
// Sent, as screen share video (including relayed repairs). Loopback is not
// counted, like in Sent.
func (m *Meter) VideoSent(to netip.Addr, payload int) {
	if m == nil || payload < 0 || to.Unmap().IsLoopback() {
		return
	}
	m.vup.Add(uint64(payload + Overhead(to)))
}

// VideoReceived marks a datagram received from from, already counted by
// Received, as screen share video.
func (m *Meter) VideoReceived(from netip.Addr, payload int) {
	if m == nil || payload < 0 || from.Unmap().IsLoopback() {
		return
	}
	m.vdn.Add(uint64(payload + Overhead(from)))
}

// MusicSent marks a datagram of payload bytes sent to to, already counted by
// Sent, as music player traffic (audio, track info and repairs).
func (m *Meter) MusicSent(to netip.Addr, payload int) {
	if m == nil || payload < 0 || to.Unmap().IsLoopback() {
		return
	}
	m.mup.Add(uint64(payload + Overhead(to)))
}

// MusicReceived marks a datagram received from from, already counted by
// Received, as music player traffic.
func (m *Meter) MusicReceived(from netip.Addr, payload int) {
	if m == nil || payload < 0 || from.Unmap().IsLoopback() {
		return
	}
	m.mdn.Add(uint64(payload + Overhead(from)))
}

// MusicTotals returns the music player part of Totals.
func (m *Meter) MusicTotals() (up, down uint64) {
	if m == nil {
		return 0, 0
	}
	return m.mup.Load(), m.mdn.Load()
}

// VideoTotals returns the screen share video part of Totals.
func (m *Meter) VideoTotals() (up, down uint64) {
	if m == nil {
		return 0, 0
	}
	return m.vup.Load(), m.vdn.Load()
}

// Totals returns the bytes sent and received since the meter was created.
func (m *Meter) Totals() (up, down uint64) {
	if m == nil {
		return 0, 0
	}
	return m.up.Load(), m.down.Load()
}

// Rates returns the send and receive rates in kbit/s, averaged over about the
// last 2 s. See AllRates.
func (m *Meter) Rates(now time.Time) (upKbps, downKbps float64) {
	r := m.AllRates(now)
	return r.Up, r.Down
}

// AllRates is Rates with the video part. It samples the counters when called
// at least 250 ms after the last sample, so callers that poll (the UI does
// while it shows the rate) get a moving average; after a pause longer than the
// window it starts over and reports zero until the next sample.
func (m *Meter) AllRates(now time.Time) Rates {
	if m == nil {
		return Rates{}
	}
	cur := sample{t: now, up: m.up.Load(), down: m.down.Load(), vup: m.vup.Load(), vdn: m.vdn.Load(), mup: m.mup.Load(), mdn: m.mdn.Load()}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.n > 0 && now.Sub(m.samples[m.n-1].t) > 2*rateWindow {
		m.n, m.rates = 0, Rates{}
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
			f := 8.0 / 1000 / dt
			s0 := m.samples[0]
			m.rates = Rates{
				Up: float64(cur.up-s0.up) * f, Down: float64(cur.down-s0.down) * f,
				VideoUp: float64(cur.vup-s0.vup) * f, VideoDown: float64(cur.vdn-s0.vdn) * f,
				MusicUp: float64(cur.mup-s0.mup) * f, MusicDown: float64(cur.mdn-s0.mdn) * f,
			}
		}
	}
	return m.rates
}
