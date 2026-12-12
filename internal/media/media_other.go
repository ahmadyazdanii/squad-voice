//go:build !windows

package media

// Reader is not available on this platform.
type Reader struct{}

// Supported reports whether SMTC works here (never).
func Supported() bool { return false }

// Open always fails with ErrUnsupported.
func Open() (*Reader, error) { return nil, ErrUnsupported }

// Close does nothing.
func (*Reader) Close() {}

// Sessions always fails with ErrUnsupported.
func (*Reader) Sessions() ([]Track, error) { return nil, ErrUnsupported }

// Now always fails with ErrUnsupported.
func (*Reader) Now(string, bool) (Track, error) { return Track{}, ErrUnsupported }

// Control always fails with ErrUnsupported.
func (*Reader) Control(string, Command) error { return ErrUnsupported }
