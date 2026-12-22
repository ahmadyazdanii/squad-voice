package server

import (
	"math"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/codec"
	"squadvoice/internal/udpsock"
)

// The addresses of memnet are synthetic and not loopback (10.0.0.1 for the
// server, 10.0.1.x for devices), so these tests need no LAN address on the
// machine they run on.

// The meter counts what really goes on the wire: payload plus 28 bytes of
// IPv4 and UDP headers, for the client and the server alike. 50 voice packets
// of 100 Opus bytes are 220-byte datagrams (the Opus bytes plus 120 bytes: transport header 9 and tag 16, routing header 8, seal 23, signature 64), 248 bytes each on the wire.
func TestMeterCountsWireBytesExactly(t *testing.T) {
	bubble(t, func(t *testing.T) {
		sm, cm := &udpsock.Meter{}, &udpsock.Meter{}
		key := kp(t)
		h := newHost(t, hostOpts{meter: sm})
		h.mem.Add(key.Public, "m", time.Now())
		guest := client.New(client.Config{Key: key, Name: "G", Bind4: "0.0.0.0:0", Network: device(t), Meter: cm})
		t.Cleanup(guest.Close)
		if err := guest.ConnectRoom(h.room()); err != nil {
			t.Fatal(err)
		}
		waitState(t, guest, client.StateConnected)
		advance(2 * time.Second) // the first ping and the rosters are done

		upBefore, downBefore := cm.Totals()
		srvUpBefore, srvDownBefore := sm.Totals()
		opus := make([]byte, 100)
		const n = 50 // the voice limiter's burst: all of them go out in the same instant
		for i := 0; i < n; i++ {
			if err := guest.SendVoice(uint16(i), 0, opus); err != nil {
				t.Fatal(err)
			}
		}
		settle()
		upAfter, downAfter := cm.Totals()
		if got := upAfter - upBefore; got != n*248 {
			t.Fatalf("client counted %d bytes for %d voice packets, want %d", got, n, n*248)
		}
		srvUpAfter, srvDownAfter := sm.Totals()
		if got := srvDownAfter - srvDownBefore; got != n*248 {
			t.Fatalf("server counted %d bytes received, want the same %d", got, n*248)
		}
		// The only other member is the host's own client, on loopback: nothing
		// goes out through the server's meter, and the guest receives nothing.
		if srvUpAfter != srvUpBefore || downAfter != downBefore {
			t.Fatalf("other traffic in the window: server sent %d, guest received %d", srvUpAfter-srvUpBefore, downAfter-downBefore)
		}
		// Handshake and pings were counted too, and loopback never is.
		if up, down := cm.Totals(); up < 164+n*248 || down == 0 {
			t.Fatalf("client totals %d/%d", up, down)
		}
		if up, _ := sm.Totals(); up == 0 {
			t.Fatal("server counted nothing sent")
		}
	})
}

// With every peer on loopback nothing is counted.
func TestMeterIgnoresLoopbackPeers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		sm := &udpsock.Meter{}
		h := newHost(t, hostOpts{meter: sm})
		key := kp(t)
		h.mem.Add(key.Public, "m", time.Now())
		// A client on the server's own machine, reaching it over loopback.
		p := newPeerNet(t, "A", key, nil, netOf(t))
		room := h.room()
		room.Candidates = []netip.AddrPort{netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), h.addr().Port())}
		if err := p.ConnectRoom(room); err != nil {
			t.Fatal(err)
		}
		waitState(t, p, client.StateConnected)
		advance(h.srv.tm.RosterInterval + time.Second) // pings, rosters and link stats went by
		if len(h.srv.Users()) != 2 {
			t.Fatalf("users %d, want the host and one client", len(h.srv.Users()))
		}
		if up, down := sm.Totals(); up != 0 || down != 0 {
			t.Fatalf("loopback traffic counted: %d/%d", up, down)
		}
	})
}

// Measures the wire rate of one active stream per quality from the sender's
// meter, over 2 s at 50 packets per second: the bytes the meter counts must be
// the Opus bytes plus 148 for every packet, and the rate is logged.
func TestMeterWireRatePerLevel(t *testing.T) {
	bubble(t, func(t *testing.T) {
		sm, cm := &udpsock.Meter{}, &udpsock.Meter{}
		key := kp(t)
		h := newHost(t, hostOpts{meter: sm})
		h.mem.Add(key.Public, "m", time.Now())
		// No pings in the measured windows (the guest's voice keeps it alive).
		tm := client.Timings{PingInterval: time.Hour, SilenceTimeout: time.Hour}
		g := client.New(client.Config{Key: key, Name: "G", Timings: tm, Bind4: "0.0.0.0:0", Network: device(t), Meter: cm})
		t.Cleanup(g.Close)
		if err := g.ConnectRoom(h.room()); err != nil {
			t.Fatal(err)
		}
		waitState(t, g, client.StateConnected)
		advance(time.Second)
		enc, _ := codec.NewEncoder()
		pcm := make([]float32, codec.FrameSamples)
		pkt := make([]byte, codec.MaxPacketBytes)
		t.Logf("%-12s %6s %8s %12s", "level", "bytes", "wire B", "kbit/s (client up, 2 s)")
		seq := uint16(0)
		for _, c := range []struct {
			name string
			s    codec.Settings
		}{
			{"v1.0.0", codec.Settings{Bitrate: 40000, FEC: true, LossPct: 10, Complexity: 5}},
			{"low", codec.QualityLow.Settings(false, 0)}, {"low+FEC", codec.QualityLow.Settings(true, 10)},
			{"medium", codec.QualityMedium.Settings(false, 0)}, {"medium+FEC", codec.QualityMedium.Settings(true, 10)},
			{"high", codec.QualityHigh.Settings(false, 0)},
		} {
			_ = enc.Apply(c.s)
			u0, _ := cm.Totals()
			start := time.Now()
			var n, opusBytes int
			for i := 0; i < 100; i++ {
				for j := range pcm {
					pcm[j] = float32(0.2 * math.Sin(float64(int(seq)*codec.FrameSamples+j)*2*math.Pi*300/48000))
				}
				n, _ = enc.Encode(pcm, pkt)
				opusBytes += n
				_ = g.SendVoice(seq, 0, pkt[:n])
				seq++
				time.Sleep(time.Until(start.Add(time.Duration(i+1) * 20 * time.Millisecond)))
			}
			settle()
			u1, _ := cm.Totals()
			// Every voice packet is its Opus bytes plus 148 on the wire. The session's own
			// control traffic (a key or member-list message now and then) may add a
			// datagram or two to a 2 s window, never more.
			want := uint64(opusBytes + 100*148)
			if got := u1 - u0; got < want || got > want+2*300 {
				t.Fatalf("%s: the meter counted %d bytes for 100 packets of %d Opus bytes, want %d plus at most two control datagrams", c.name, got, opusBytes, want)
			}
			el := time.Since(start).Seconds()
			t.Logf("%-12s %6d %8d %12.1f", c.name, n, (u1-u0)/100, float64(u1-u0)*8/1000/el)
		}
	})
}
