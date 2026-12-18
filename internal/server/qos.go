package server

import (
	"net/netip"
	"time"

	"squadvoice/internal/qos"
	"squadvoice/internal/udpsock"
)

// qosReconcile is how often the QoS worker re-checks every user, in case a
// notification was dropped.
const qosReconcile = 5 * time.Second

// qosNotify asks the QoS worker to look at sc again (it was admitted, roamed
// to a new address, or left). It never blocks and never allocates, so the
// voice path may call it; if the queue is full the periodic pass catches up.
func (s *Server) qosNotify(sc *sess) {
	select {
	case s.qosQ <- sc:
	default:
	}
}

type qosEntry struct {
	dest netip.AddrPort
	flow *qos.Flow // nil: marking failed or was skipped for dest; not retried until dest changes
}

// qosWorker keeps one qWave flow per admitted user, from our socket to the
// user's current address, so the voice we send them is marked as voice
// (Wi-Fi priority on their downlink path). It owns every qWave call, which
// can take milliseconds and are best effort: failures are ignored.
func (s *Server) qosWorker() {
	m := qos.New()
	defer m.Close()
	have := map[*sess]*qosEntry{}
	drop := func(sc *sess) {
		if e := have[sc]; e != nil {
			e.flow.Close()
			delete(have, sc)
		}
	}
	sync := func(sc *sess) {
		if sc.state.Load() != stAdmitted {
			drop(sc)
			return
		}
		ep := sc.loc.Load()
		if ep == nil {
			return
		}
		if e := have[sc]; e != nil {
			if e.dest == ep.addr {
				return
			}
			drop(sc)
		}
		e := &qosEntry{dest: ep.addr}
		if !qos.Skip(ep.addr) {
			if sk, ok := udpsock.Socket(ep.conn); !ok {
			} else if f, err := m.Add(sk, ep.addr); err == nil {
				e.flow = f
			}
		}
		have[sc] = e
	}
	t := time.NewTicker(qosReconcile)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case sc := <-s.qosQ:
			sync(sc)
		case <-t.C:
			for sc := range have {
				sync(sc)
			}
			for _, sc := range *s.room.Load() {
				sync(sc)
			}
		}
	}
}
