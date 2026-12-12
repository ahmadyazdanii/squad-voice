//go:build !windows

package appaudio

// Capture is not available on this platform.
type Capture struct{}

// Supported reports whether per-process capture works here (never).
func Supported() bool { return false }

// Start always fails with ErrUnsupported.
func Start(Config) (*Capture, error) { return nil, ErrUnsupported }

// Stop does nothing.
func (*Capture) Stop() {}

// Stats returns zero values.
func (*Capture) Stats() Stats { return Stats{} }

// Done returns a closed channel.
func (*Capture) Done() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// Err returns ErrUnsupported.
func (*Capture) Err() error { return ErrUnsupported }

// ListSessions always fails with ErrUnsupported.
func ListSessions() ([]Session, error) { return nil, ErrUnsupported }
