package client_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/server"
)

func key(t testing.TB) proto.Keypair {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func timings() client.Timings {
	return client.Timings{
		HandshakeTimeout: 450 * time.Millisecond, HandshakeRetransmit: 50 * time.Millisecond,
		PingInterval: 100 * time.Millisecond, SilenceTimeout: 600 * time.Millisecond,
		BackoffStart: 30 * time.Millisecond, BackoffMax: 150 * time.Millisecond, ReconnectGiveUp: 2 * time.Second,
	}
}

func eventually(t testing.TB, what string, f func() bool) {
	t.Helper()
	dl := time.Now().Add(10 * time.Second)
	for time.Now().Before(dl) {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// recorder collects what a client's callbacks deliver.
type recorder struct {
	mu    sync.Mutex
	caps  []proto.Caps
	video []rxVideo
	fb    []proto.SharerFeedback
}

type rxVideo struct {
	sharer uint8
	h      proto.VideoHeader
	data   []byte
}

func (r *recorder) config(k proto.Keypair, name string) client.Config {
	return client.Config{
		Key: k, Name: name, Timings: timings(), Bind4: "127.0.0.1:0",
		OnCaps: func(c proto.Caps) { r.mu.Lock(); r.caps = append(r.caps, c); r.mu.Unlock() },
		OnVideo: func(s uint8, h proto.VideoHeader, d []byte) {
			r.mu.Lock()
			r.video = append(r.video, rxVideo{s, h, append([]byte(nil), d...)})
			r.mu.Unlock()
		},
		OnSharerFeedback: func(f proto.SharerFeedback) {
			f.Nacks = append([]uint16(nil), f.Nacks...)
			r.mu.Lock()
			r.fb = append(r.fb, f)
			r.mu.Unlock()
		},
	}
}

type pair struct {
	srv           *server.Server
	host, guest   *client.Session
	hostR, gstR   *recorder
	hostID, gstID uint8
}

// newPair starts a real server with the host's own client and one guest.
func newPair(t *testing.T) *pair {
	t.Helper()
	ident, hostKey := key(t), key(t)
	_, hostSign, _ := ed25519.GenerateKey(rand.Reader)
	room := e2e.RoomID{9, 8, 7, 6, 5, 4, 3, 2}
	epochs := &client.MemEpochs{}
	mem, err := members.Open("")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.LocalAddr().(*net.UDPAddr).AddrPort()
	l.Close()
	srv, err := server.Start(server.Config{
		Identity: ident, HostSign: hostSign.Public().(ed25519.PublicKey), Room: room, HostClientKey: hostKey.Public, Members: mem,
		Listen4: addr.String(), DisableIPv6: true, Candidates: []netip.AddrPort{addr},
		NAT: server.NATConfig{DisableUPnP: true, DisableSTUN: true},
		Timings: server.Timings{
			UnconfirmedTTL: 800 * time.Millisecond, SilenceTimeout: 1500 * time.Millisecond,
			WaitingTimeout: 5 * time.Second, RosterInterval: 100 * time.Millisecond,
			StatusInterval: 100 * time.Millisecond, Tick: 20 * time.Millisecond, LinkStatsInterval: 100 * time.Millisecond,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	p := &pair{srv: srv, hostR: &recorder{}, gstR: &recorder{}}
	hc := p.hostR.config(hostKey, "Host")
	hc.E2EKey, hc.Sign = &ident, hostSign
	hc.Host = &client.HostConfig{Room: room, Epochs: epochs, KeyOf: srv.UserKey}
	p.host = client.New(hc)
	t.Cleanup(p.host.Close)
	if err := p.host.ConnectDirect(ident.Public, srv.Addr()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "host connected", func() bool { return p.host.State() == client.StateConnected })

	code, _, err := srv.CreateInvite(invite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p.guest = client.New(p.gstR.config(key(t), "Guest"))
	t.Cleanup(p.guest.Close)
	if err := p.guest.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	eventually(t, "guest pending", func() bool { return len(srv.Pending()) == 1 })
	if err := srv.Allow(srv.Pending()[0].ID, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "guest connected", func() bool {
		return p.guest.State() == client.StateConnected && len(p.guest.Roster()) == 2
	})
	p.hostID, p.gstID = p.host.Status().UserID, p.guest.Status().UserID
	return p
}

func TestShareCapsFromServer(t *testing.T) {
	p := newPair(t)
	eventually(t, "caps at the guest", func() bool { return p.guest.ShareCaps().MayShare })
	if c := p.guest.ShareCaps(); !c.Supported || c.Reason != proto.ShareOK {
		t.Fatalf("caps %+v", c)
	}
	p.gstR.mu.Lock()
	n := len(p.gstR.caps)
	p.gstR.mu.Unlock()
	if n == 0 {
		t.Fatal("OnCaps not called")
	}
	// A policy change reaches the client as new Caps with the reason.
	p.srv.SetSharePolicy(server.SharePolicyNobody)
	eventually(t, "caps change", func() bool { return !p.guest.ShareCaps().MayShare })
	if c := p.guest.ShareCaps(); !c.Supported || c.Reason != proto.ShareNotAllowed {
		t.Fatalf("caps %+v", c)
	}
	p.srv.SetSharePolicy(server.SharePolicyHostOnly)
	eventually(t, "host may share, guest may not", func() bool { return p.host.ShareCaps().MayShare })
	if p.guest.ShareCaps().MayShare {
		t.Fatal("guest may share under host-only")
	}
}

func TestNoCapsMeansUnsupported(t *testing.T) {
	s := client.New(client.Config{})
	defer s.Close()
	if c := s.ShareCaps(); c.Supported || c.MayShare || c.Reason != proto.ShareOK {
		t.Fatalf("fresh session: %+v", c)
	}
	for _, tc := range []struct {
		name string
		caps *proto.Caps
		want client.ShareCaps
	}{
		{"none", nil, client.ShareCaps{}},
		{"bits without the support bit", &proto.Caps{Bits: proto.CapMayShare}, client.ShareCaps{}},
		{"supported", &proto.Caps{Bits: proto.CapScreenShare, Reason: proto.ShareBusy}, client.ShareCaps{Supported: true, Reason: proto.ShareBusy}},
		{"may share clears the reason", &proto.Caps{Bits: proto.CapScreenShare | proto.CapMayShare, Reason: proto.ShareBusy},
			client.ShareCaps{Supported: true, MayShare: true}},
	} {
		if got := client.ShareCapsFrom(tc.caps); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestShareSendsFailWhenNotConnected(t *testing.T) {
	s := client.New(client.Config{})
	defer s.Close()
	if s.Connected() {
		t.Fatal("connected")
	}
	h := proto.VideoHeader{Frags: 1}
	for name, err := range map[string]error{
		"state":    s.SendShareState(proto.ShareState{}),
		"watch":    s.SendWatch(1, true),
		"feedback": s.SendViewerFeedback(proto.ViewerFeedback{}),
		"video":    s.SendVideo(h, []byte{1}),
		"payload":  s.SendVideoPayload(proto.AppendVideoC2S(nil, h, []byte{1})),
	} {
		if err != client.ErrNotConnected {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVideoAndFeedbackThroughTheRealServer(t *testing.T) {
	p := newPair(t)
	eventually(t, "may share", func() bool { return p.guest.ShareCaps().MayShare })
	st := proto.ShareState{Flags: proto.ShareActive, Stream: 9, Width: 640, Height: 360, FPS: 30}
	send := func() {
		if err := p.guest.SendShareState(st); err != nil {
			t.Fatal(err)
		}
	}
	send()
	eventually(t, "host sees the sharer", func() bool {
		for _, u := range p.host.Roster() {
			if u.ID == p.gstID && u.Flags&proto.FlagSharing != 0 {
				return true
			}
		}
		return false
	})
	watch := func() {
		if err := p.host.SendWatch(p.gstID, true); err != nil {
			t.Fatal(err)
		}
	}
	watch()
	eventually(t, "sharer counts the viewer", func() bool {
		watch() // refreshed like the viewer does
		send()
		p.gstR.mu.Lock()
		defer p.gstR.mu.Unlock()
		for _, f := range p.gstR.fb {
			if f.Viewers == 1 && f.Stream == 9 {
				return true
			}
		}
		return false
	})
	sent0, recv0 := p.guest.VideoBytes()
	if recv0 != 0 {
		t.Fatalf("the sharer received video: %d", recv0)
	}

	// Video flows from the sharer to the viewer, intact.
	payload := bytes.Repeat([]byte{0xAB, 0xCD, 0xEF}, 300) // 900 bytes
	for i := 0; i < 20; i++ {
		h := proto.VideoHeader{Stream: 9, Seq: uint16(i), Frame: uint16(i / 2), Frag: uint16(i % 2), Frags: 2, TS: 1234 + uint32(i)}
		if i == 0 {
			h.Flags = proto.VideoKeyframe
		}
		if err := p.guest.SendVideo(h, payload); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		watch()
	}
	eventually(t, "20 packets at the viewer", func() bool {
		p.hostR.mu.Lock()
		defer p.hostR.mu.Unlock()
		return len(p.hostR.video) >= 20
	})
	p.hostR.mu.Lock()
	got := p.hostR.video[:20]
	for i, v := range got {
		if v.sharer != p.gstID || v.h.Seq != uint16(i) || v.h.Stream != 9 || v.h.TS != 1234+uint32(i) ||
			!bytes.Equal(v.data, payload) || (i == 0) != (v.h.Flags&proto.VideoKeyframe != 0) {
			t.Fatalf("packet %d: %+v", i, v.h)
		}
	}
	p.hostR.mu.Unlock()
	sent1, _ := p.guest.VideoBytes()
	_, recv1 := p.host.VideoBytes()
	want := uint64(20 * (len(payload) + proto.VideoC2SHeaderLen))
	if sent1-sent0 < want || recv1 < want {
		t.Fatalf("video bytes: sent %d received %d, at least %d expected", sent1-sent0, recv1, want)
	}
	if hs, _ := p.host.VideoBytes(); hs != 0 {
		t.Fatalf("the viewer sent video: %d", hs)
	}
	// Video bytes are counted apart from the voice and control traffic.
	if err := p.guest.SendVoice(1, 0, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if s2, _ := p.guest.VideoBytes(); s2 != sent1 {
		t.Fatalf("voice counted as video: %d vs %d", s2, sent1)
	}

	// A viewer's keyframe request and NACK reach the sharer as SharerFeedback.
	p.gstR.mu.Lock()
	p.gstR.fb = nil
	p.gstR.mu.Unlock()
	for i := 0; i < 5; i++ {
		_ = p.host.SendViewerFeedback(proto.ViewerFeedback{Sharer: p.gstID, Stream: 9, Flags: proto.FeedbackKeyframe, Loss: 3, RecvKbps: 800})
		time.Sleep(10 * time.Millisecond)
	}
	eventually(t, "keyframe request at the sharer", func() bool {
		send()
		p.gstR.mu.Lock()
		defer p.gstR.mu.Unlock()
		for _, f := range p.gstR.fb {
			if f.Flags&proto.FeedbackKeyframe != 0 && f.Stream == 9 {
				return true
			}
		}
		return false
	})
	// Stop: three inactive states end the share.
	for i := 0; i < 3; i++ {
		_ = p.guest.SendShareState(proto.ShareState{Stream: 9})
	}
	eventually(t, "roster shows the share ended", func() bool {
		for _, u := range p.host.Roster() {
			if u.ID == p.gstID && u.Flags&proto.FlagSharing != 0 {
				return false
			}
		}
		return true
	})
}

func TestVideoCallbackMayNotKeepData(t *testing.T) {
	// OnVideo's data aliases the receive buffer; the recorder copies. This
	// documents (and checks) that two different packets arrive with their own
	// contents, i.e. the copy is what makes them stable.
	p := newPair(t)
	eventually(t, "may share", func() bool { return p.guest.ShareCaps().MayShare })
	_ = p.guest.SendShareState(proto.ShareState{Flags: proto.ShareActive, Stream: 2, Width: 320, Height: 180, FPS: 15})
	eventually(t, "sharing", func() bool {
		for _, u := range p.host.Roster() {
			if u.ID == p.gstID && u.Flags&proto.FlagSharing != 0 {
				return true
			}
		}
		return false
	})
	_ = p.host.SendWatch(p.gstID, true)
	time.Sleep(50 * time.Millisecond)
	for i := 0; i < 6; i++ {
		_ = p.guest.SendVideo(proto.VideoHeader{Stream: 2, Seq: uint16(i), Frags: 1}, bytes.Repeat([]byte{byte(i + 1)}, 100+i))
		_ = p.host.SendWatch(p.gstID, true)
		time.Sleep(5 * time.Millisecond)
	}
	eventually(t, "packets", func() bool { p.hostR.mu.Lock(); defer p.hostR.mu.Unlock(); return len(p.hostR.video) >= 6 })
	p.hostR.mu.Lock()
	defer p.hostR.mu.Unlock()
	for i, v := range p.hostR.video[:6] {
		if len(v.data) != 100+i || v.data[0] != byte(i+1) {
			t.Fatalf("packet %d content %d bytes first %d", i, len(v.data), v.data[0])
		}
	}
}

func TestShareAudioThroughTheRealServer(t *testing.T) {
	p := newPair(t)
	type rx struct {
		sharer uint8
		h      proto.ShareAudioHeader
		opus   []byte
	}
	eventually(t, "may share", func() bool { return p.guest.ShareCaps().MayShare })
	st := proto.ShareState{Flags: proto.ShareActive | proto.ShareAudio, Stream: 4, Width: 640, Height: 360, FPS: 30}
	send := func() { _ = p.guest.SendShareState(st) }
	send()
	eventually(t, "the roster says the share has sound", func() bool {
		for _, u := range p.host.Roster() {
			if u.ID == p.gstID && u.Flags&proto.FlagSharing != 0 && u.Flags&proto.FlagShareAudio != 0 {
				return true
			}
		}
		return false
	})
	// A second guest receives the sound through OnShareAudio.
	viewerGot := make(chan rx, 64)
	vcfg := client.Config{Key: key(t), Name: "Viewer", Timings: timings(), Bind4: "127.0.0.1:0",
		OnShareAudio: func(s uint8, h proto.ShareAudioHeader, o []byte) {
			viewerGot <- rx{s, h, append([]byte(nil), o...)}
		}}
	code, _, err := p.srv.CreateInvite(invite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	viewer := client.New(vcfg)
	t.Cleanup(viewer.Close)
	if err := viewer.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	eventually(t, "viewer pending", func() bool { return len(p.srv.Pending()) == 1 })
	if err := p.srv.Allow(p.srv.Pending()[0].ID, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "viewer connected", func() bool { return viewer.State() == client.StateConnected })
	sent0, _ := p.guest.VideoBytes()
	opus := bytes.Repeat([]byte{0x5A}, 250)
	eventually(t, "sound at the viewer", func() bool {
		send()
		_ = viewer.SendWatch(p.gstID, true)
		_ = p.guest.SendShareAudio(proto.ShareAudioHeader{Stream: 4, Seq: 7, TS: 99, Flags: proto.ShareAudioDTX}, opus)
		select {
		case r := <-viewerGot:
			return r.sharer == p.gstID && r.h.Stream == 4 && r.h.Seq == 7 && r.h.TS == 99 && r.h.DTX() && bytes.Equal(r.opus, opus)
		default:
			return false
		}
	})
	sent1, _ := p.guest.VideoBytes()
	if sent1 <= sent0 {
		t.Fatalf("share sound is not counted as share traffic: %d -> %d", sent0, sent1)
	}
	if _, recv := viewer.VideoBytes(); recv == 0 {
		t.Fatal("received share sound is not counted as share traffic")
	}
	if err := p.guest.SendShareAudio(proto.ShareAudioHeader{}, nil); err != client.ErrTooLarge {
		t.Fatalf("empty frame: %v", err)
	}
	if err := p.guest.SendShareAudio(proto.ShareAudioHeader{}, make([]byte, proto.MaxShareAudio+1)); err != client.ErrTooLarge {
		t.Fatalf("oversized frame: %v", err)
	}
}

func TestShareAudioSendFailsWhenNotConnected(t *testing.T) {
	s := client.New(client.Config{})
	defer s.Close()
	if err := s.SendShareAudio(proto.ShareAudioHeader{}, []byte{1}); err != client.ErrNotConnected {
		t.Fatal(err)
	}
}
