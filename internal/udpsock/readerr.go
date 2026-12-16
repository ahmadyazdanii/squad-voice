package udpsock

import (
	"errors"
	"net"
	"time"
)

// ReadBufSize is the size of the buffer every receive loop reads into. It is
// the largest possible UDP payload, so a datagram of any size a remote can
// send is an ordinary datagram that the caller drops by its length. With a
// smaller buffer Windows fails the read with WSAEMSGSIZE, and a stranger could
// keep the loop in its error path.
const ReadBufSize = 65535

// ReadErrors decides what a receive loop does with a failed read.
//
// The zero value is ready. A closed socket ends the loop. An error that a
// remote host can cause (an ICMP port-unreachable shown as a connection reset
// on Windows, an oversize datagram) is never counted and never slows the loop
// down. Only an unknown error that keeps coming is answered with a short
// sleep, so a socket that fails for good does not spin.
type ReadErrors struct{ fails int }

// Handle returns true when the loop must stop. Otherwise it may have slept and
// the loop should read again.
func (r *ReadErrors) Handle(err error) (stop bool) {
	if err == nil {
		r.fails = 0
		return false
	}
	if errors.Is(err, net.ErrClosed) {
		return true
	}
	if remoteCaused(err) {
		return false
	}
	if r.fails++; r.fails > 8 {
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// OK resets the count after a successful read.
func (r *ReadErrors) OK() { r.fails = 0 }
