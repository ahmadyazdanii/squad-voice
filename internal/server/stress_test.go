package server

import (
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
)

// Management calls racing with joins, leaves, and voice must neither panic
// nor deadlock, and must leave the server consistent.
func TestManagementUnderChurn(t *testing.T) {
	bubble(t, func(t *testing.T) { managementUnderChurn(t) })
}

func managementUnderChurn(t *testing.T) {
	h := newHost(t, hostOpts{})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
					time.Sleep(time.Millisecond)
				}
			}
		}()
	}
	run(func() {
		for _, p := range h.srv.Pending() {
			if p.ID%2 == 0 {
				h.srv.Allow(p.ID, p.ID%4 == 0)
			} else {
				h.srv.Deny(p.ID)
			}
		}
	})
	run(func() {
		for _, u := range h.srv.Users() {
			if !u.Host && u.ID%3 == 0 {
				h.srv.SetServerMuted(u.ID, true)
			}
		}
		h.srv.Members()
		h.srv.Invites()
		h.srv.Status()
	})
	run(func() { h.srv.SetLocked(!h.srv.Locked()) })
	run(func() {
		for _, m := range h.srv.Members() {
			h.srv.RemoveMember(m.Key)
		}
	})

	var cw sync.WaitGroup
	for i := 0; i < 6; i++ {
		cw.Add(1)
		go func() {
			defer cw.Done()
			for j := 0; j < 3; j++ {
				code, _, err := h.srv.CreateInvite(invite.Options{})
				if err != nil {
					continue
				}
				p := newPeer(t, "churn")
				p.ConnectInvite(code)
				deadline := time.Now().Add(700 * time.Millisecond)
				for time.Now().Before(deadline) && p.State() != client.StateEnded {
					p.SendVoice(1, 0, make([]byte, 80))
					time.Sleep(20 * time.Millisecond)
				}
				p.Close()
			}
		}()
	}
	cw.Wait()
	close(stop)
	wg.Wait()
	h.srv.SetLocked(false)
	advanceUntil(t, h.srv.tm.SilenceTimeout+h.srv.tm.UnconfirmedTTL, 100*time.Millisecond, "settled", func() bool {
		return len(h.srv.Users()) == 1 && len(h.srv.Pending()) == 0
	})
	// A peer that closed in the middle of its handshake, or whose goodbye was
	// lost, leaves a session that is in neither list: expire drops it after
	// UnconfirmedTTL or SilenceTimeout. Only one that outlives both is a leak.
	leaked := func() (int, int, int) {
		h.srv.mu.RLock()
		defer h.srv.mu.RUnlock()
		return len(h.srv.sessions), len(h.srv.byInit), len(h.srv.byKey)
	}
	advanceUntil(t, h.srv.tm.UnconfirmedTTL+h.srv.tm.SilenceTimeout+time.Second, 20*time.Millisecond, "the leftovers to expire", func() bool {
		ns, ni, nk := leaked()
		return ns == 1 && ni == 1 && nk == 1
	})
}
