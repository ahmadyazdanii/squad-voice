package udpsock

import (
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func TestReadErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var r ReadErrors
		if !r.Handle(net.ErrClosed) {
			t.Fatal("a closed socket must end the loop")
		}
		// An error a remote can cause never slows the loop down, however often it comes.
		start := time.Now()
		for i := 0; i < 200; i++ {
			if r.Handle(&net.OpError{Err: osErrMsgSize()}) {
				t.Fatal("an oversize datagram ended the loop")
			}
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("remote-caused errors slowed the loop: %v", d)
		}
		// An unknown error that persists backs off.
		start = time.Now()
		unknown := errors.New("unknown")
		for i := 0; i < 8+20; i++ {
			r.Handle(unknown)
		}
		// The first 8 are free, each of the 20 after them waits 5 ms.
		if d := time.Since(start); d != 100*time.Millisecond {
			t.Fatalf("a persistent unknown error backed off for %v, want 100ms", d)
		}
		r.OK()
	})
}
