//go:build windows

package audio

import (
	"runtime"
	"syscall"

	"golang.org/x/sys/windows"
)

// withCOM runs f on a locked OS thread that is a member of the COM MTA.
func withCOM(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	if err == nil || err == syscall.Errno(1) {
		defer windows.CoUninitialize()
	}
	return f()
}

func flowCode(f Flow) int {
	if f == FlowCapture {
		return eCapture
	}
	return eRender
}

// DefaultDevice returns the default (eConsole) device of the given flow.
func DefaultDevice(flow Flow) (DeviceInfo, error) {
	var info DeviceInfo
	err := withCOM(func() error {
		enum, err := createEnumerator()
		if err != nil {
			return err
		}
		defer enum.release()
		dev, err := enum.getDefaultEndpoint(flowCode(flow))
		if err != nil {
			return err
		}
		defer dev.release()
		id, err := dev.id()
		if err != nil {
			return err
		}
		info = DeviceInfo{ID: id, Name: dev.friendlyName(), IsDefault: true}
		return nil
	})
	return info, err
}

// ListDevices enumerates active devices of the given flow. A missing default
// device is not an error: no entry is marked IsDefault then.
func ListDevices(flow Flow) ([]DeviceInfo, error) {
	var out []DeviceInfo
	err := withCOM(func() error {
		enum, err := createEnumerator()
		if err != nil {
			return err
		}
		defer enum.release()

		defID := ""
		if d, err := enum.getDefaultEndpoint(flowCode(flow)); err == nil {
			defID, _ = d.id()
			d.release()
		}

		coll, err := enum.enumAudioEndpoints(flowCode(flow))
		if err != nil {
			return err
		}
		defer coll.release()
		n, err := coll.count()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			dev, err := coll.item(i)
			if err != nil {
				continue
			}
			id, err := dev.id()
			if err == nil {
				out = append(out, DeviceInfo{ID: id, Name: dev.friendlyName(), IsDefault: id == defID})
			}
			dev.release()
		}
		return nil
	})
	return out, err
}

func defaultDeviceID(flow Flow) func() (string, error) {
	return func() (string, error) {
		d, err := DefaultDevice(flow)
		return d.ID, err
	}
}
