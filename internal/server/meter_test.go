package server

import (
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/codec"
	"squadvoice/internal/members"
	"squadvoice/internal/udpsock"
)

// lanIPv4 returns an address of this machine that is not loopback and that
// really carries UDP to itself (a VPN or virtual adapter may not), or skips.
func lanIPv4(t *testing.T) netip.Addr {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP.To4())
		if !ok || !ip.Is4() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		if echoWorks(ip) {
			return ip
		}
	}
	t.Skip("no non-loopback IPv4 address that carries UDP to this machine")
	return netip.Addr{}
}

// echoWorks sends a datagram between two sockets bound to ip and back.
func echoWorks(ip netip.Addr) bool {
	srv, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		return false
	}
	defer srv.Close()
	cli, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		return false
	}
	defer cli.Close()
	dst := srv.LocalAddr().(*net.UDPAddr).AddrPort()
	cli.SetDeadline(time.Now().Add(slow(500 * time.Millisecond)))
	srv.SetDeadline(time.Now().Add(slow(500 * time.Millisecond)))
	if _, err := cli.WriteToUDPAddrPort([]byte("x"), dst); err != nil {
		return false
	}
	buf := make([]byte, 16)
	_, from, err := srv.ReadFromUDPAddrPort(buf)
	if err != nil {
		return false
	}
	if _, err := srv.WriteToUDPAddrPort([]byte("y"), from); err != nil {
		return false
	}
	_, _, err = cli.ReadFromUDPAddrPort(buf)
	return err == nil
}

// The meter counts what really goes on the wire: payload plus 28 bytes of
// IPv4 and UDP headers, for the client and the server alike. 50 voice packets
// of 100 Opus bytes are 129-byte datagrams, 157 bytes each on the wire.
func TestMeterCountsWireBytesExactly(t *testing.T) {
	lan := lanIPv4(t)
	sm, cm := &udpsock.Meter{}, &udpsock.Meter{}
	ident, key := kp(t), kp(t)
	mem, err := members.Open(filepath.Join(t.TempDir(), "members.json"))
	if err != nil {
		t.Fatal(err)
	}
	mem.Add(key.Public, "m", time.Now())
	srv, err := Start(Config{
		Identity: ident, HostClientKey: kp(t).Public, Members: mem, Meter: sm,
		Listen4: netip.AddrPortFrom(lan, 0).String(), DisableIPv6: true, Candidates: []netip.AddrPort{}, Timings: srvTimings(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	tm := cliTimings()
	tm.PingInterval = time.Minute // keep the measured window free of pings
	tm.SilenceTimeout = time.Minute
	guest := client.New(client.Config{Key: key, Name: "G", Timings: tm, Bind4: netip.AddrPortFrom(lan, 0).String(), Meter: cm})
	t.Cleanup(guest.Close)
	if err := guest.ConnectRoom(client.Room{HostKey: ident.Public, Candidates: []netip.AddrPort{srv.Addr()}}); err != nil {
		t.Fatal(err)
	}
	waitState(t, guest, client.StateConnected)
	time.Sleep(slow(400 * time.Millisecond)) // handshake, first ping and rosters are done

	upBefore, _ := cm.Totals()
	_, srvDownBefore := sm.Totals()
	opus := make([]byte, 100)
	const n = 50
	for i := 0; i < n; i++ {
		if err := guest.SendVoice(uint16(i), 0, opus); err != nil {
			t.Fatal(err)
		}
	}
	upAfter, _ := cm.Totals()
	if got := upAfter - upBefore; got != n*157 {
		t.Fatalf("client counted %d bytes for %d voice packets, want %d", got, n, n*157)
	}
	eventually(t, 2*time.Second, "server counts the same bytes", func() bool {
		_, d := sm.Totals()
		return d-srvDownBefore >= n*157
	})
	// Handshake and pings were counted too, and loopback never is.
	if up, down := cm.Totals(); up < 164+n*157 || down == 0 {
		t.Fatalf("client totals %d/%d", up, down)
	}
	if up, _ := sm.Totals(); up == 0 {
		t.Fatal("server counted nothing sent")
	}
}

// With every peer on loopback nothing is counted.
func TestMeterIgnoresLoopbackPeers(t *testing.T) {
	sm := &udpsock.Meter{}
	h := newHost(t, hostOpts{meter: sm})
	p := newPeer(t, "A")
	h.mem.Add(p.key.Public, "m", time.Now())
	if err := p.ConnectDirect(h.ident.Public, h.addr()); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, client.StateConnected)
	time.Sleep(300 * time.Millisecond)
	if up, down := sm.Totals(); up != 0 || down != 0 {
		t.Fatalf("loopback traffic counted: %d/%d", up, down)
	}
}

// Measures the real wire rate of one active stream per quality, from the
// sender's and the server's meters, over 2 s at 50 packets per second.
func TestMeterWireRatePerLevel(t *testing.T) {
	lan := lanIPv4(t)
	sm, cm := &udpsock.Meter{}, &udpsock.Meter{}
	ident, key := kp(t), kp(t)
	mem, _ := members.Open(filepath.Join(t.TempDir(), "members.json"))
	mem.Add(key.Public, "m", time.Now())
	srv, err := Start(Config{Identity: ident, HostClientKey: kp(t).Public, Members: mem, Meter: sm,
		Listen4: netip.AddrPortFrom(lan, 0).String(), DisableIPv6: true, Candidates: []netip.AddrPort{}, Timings: srvTimings()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	tm := cliTimings()
	tm.PingInterval, tm.SilenceTimeout = time.Minute, time.Minute
	g := client.New(client.Config{Key: key, Name: "G", Timings: tm, Bind4: netip.AddrPortFrom(lan, 0).String(), Meter: cm})
	t.Cleanup(g.Close)
	if err := g.ConnectRoom(client.Room{HostKey: ident.Public, Candidates: []netip.AddrPort{srv.Addr()}}); err != nil {
		t.Fatal(err)
	}
	waitState(t, g, client.StateConnected)
	time.Sleep(300 * time.Millisecond)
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
		var n int
		for i := 0; i < 100; i++ {
			for j := range pcm {
				pcm[j] = float32(0.2 * math.Sin(float64(int(seq)*codec.FrameSamples+j)*2*math.Pi*300/48000))
			}
			n, _ = enc.Encode(pcm, pkt)
			_ = g.SendVoice(seq, 0, pkt[:n])
			seq++
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * 20 * time.Millisecond)))
		}
		u1, _ := cm.Totals()
		el := time.Since(start).Seconds()
		t.Logf("%-12s %6d %8d %12.1f", c.name, n, (u1-u0)/100, float64(u1-u0)*8/1000/el)
	}
}
