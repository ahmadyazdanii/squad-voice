package server

import (
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// An exact repeat of an Init is answered with the cached Response only while its
// session is unconfirmed (the sender may not have the Response yet). Once the
// session has carried Data, a repeat gets nothing, however many times it comes.
func TestRepeatedInitIsAnsweredOnlyWhileUnconfirmed(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		c := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
		if !c.tryHandshake() {
			t.Fatal("handshake")
		}
		// unconfirmed: a repeat from another socket is answered with the same Response
		replayer := rawSocket(t)
		replayer.WriteToUDPAddrPort(c.in.Datagram(), h.addr())
		replayer.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 2000)
		if n, _, err := replayer.ReadFromUDPAddrPort(buf); err != nil || n != proto.ResponseLen || buf[0] != proto.TypeResponse {
			t.Fatalf("a repeat of an unconfirmed Init got %d bytes, %v", n, err)
		}
		c.send(proto.AppendPing(nil, proto.Ping{}))
		until(t, "admitted", func() bool { return len(h.srv.Users()) == 2 })
		for i := 0; i < 5; i++ {
			replayer.WriteToUDPAddrPort(c.in.Datagram(), h.addr())
		}
		settle() // everything the server sent has arrived: what is not queued now never comes
		replayer.SetReadDeadline(time.Now())
		if n, _, err := replayer.ReadFromUDPAddrPort(buf); err == nil {
			t.Fatalf("a repeat of a confirmed session's Init got %d bytes", n)
		}
		// the session is untouched
		c.send(appendVoiceC2S(1, 0, make([]byte, 40)))
		until(t, "voice", func() bool { return h.voiceFrom(c.uid) >= 1 })
	})
}
