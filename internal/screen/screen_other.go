//go:build !windows

package screen

import "unsafe"

// Device is a placeholder: GPU capture only exists on Windows.
type Device struct{}

// LUID returns the zero value.
func (d *Device) LUID() LUID { return LUID{} }

// AdapterName returns "".
func (d *Device) AdapterName() string { return "" }

// VendorID returns 0.
func (d *Device) VendorID() uint32 { return 0 }

// Pointer returns nil.
func (d *Device) Pointer() unsafe.Pointer { return nil }

// Close does nothing.
func (d *Device) Close() {}

// OpenDefaultDevice is not supported here.
func OpenDefaultDevice() (*Device, error) { return nil, ErrUnsupported }

// OpenDeviceForMonitor is not supported here.
func OpenDeviceForMonitor(uintptr) (*Device, error) { return nil, ErrUnsupported }

// UploadNV12 is not supported here.
func (d *Device) UploadNV12([]byte, int, int) (*Frame, error) { return nil, ErrUnsupported }

// ReadNV12 is not supported here.
func (f *Frame) ReadNV12([]byte) ([]byte, error) { return nil, ErrUnsupported }

// Sources is not supported here.
func Sources() ([]Source, error) { return nil, ErrUnsupported }

// IsSupported is always false here.
func IsSupported() bool { return false }

// ExcludeFromCapture is not supported here.
func ExcludeFromCapture(uintptr) error { return ErrUnsupported }

// IncludeInCapture is not supported here.
func IncludeInCapture(uintptr) error { return ErrUnsupported }

// SetCaptureExcluded is not supported here.
func SetCaptureExcluded(uintptr, bool) error { return ErrUnsupported }

// Capturer is a placeholder.
type Capturer struct{}

// Start is not supported here.
func Start(Source, Options, Handler) (*Capturer, error) { return nil, ErrUnsupported }

// Stop does nothing.
func (c *Capturer) Stop() {}

// Done returns a closed channel.
func (c *Capturer) Done() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// Err returns ErrUnsupported.
func (c *Capturer) Err() error { return ErrUnsupported }

// Device returns nil.
func (c *Capturer) Device() *Device { return nil }

// OutputSize returns 0, 0.
func (c *Capturer) OutputSize() (int, int) { return 0, 0 }

// Stats returns zero counters.
func (c *Capturer) Stats() Stats { return Stats{} }

// ProcessIdentity is not supported here.
func ProcessIdentity(uint32) (string, uint64, error) { return "", 0, ErrUnsupported }

// WindowAlive is always false here.
func WindowAlive(uintptr) bool { return false }
