package udpsock

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestReadErrors(t *testing.T) {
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
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("remote-caused errors slowed the loop: %v", d)
	}
	// An unknown error that persists backs off.
	start = time.Now()
	unknown := errors.New("unknown")
	for i := 0; i < 8+20; i++ {
		r.Handle(unknown)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("a persistent unknown error did not back off")
	}
	r.OK()
}
