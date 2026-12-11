//go:build windows

package sched

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// From processthreadsapi.h (Windows SDK 10.0.26100):
//
//	BOOL SetProcessInformation(HANDLE, PROCESS_INFORMATION_CLASS, LPVOID, DWORD);
//	ProcessPowerThrottling = 4  (PROCESS_POWER_THROTTLING_STATE)
//	typedef struct { ULONG Version; ULONG ControlMask; ULONG StateMask; } PROCESS_POWER_THROTTLING_STATE;
//	PROCESS_POWER_THROTTLING_CURRENT_VERSION 1, PROCESS_POWER_THROTTLING_EXECUTION_SPEED 0x1
//
// ControlMask selects the mechanisms the caller decides; for those, a clear
// StateMask bit turns the mechanism off. ControlMask 0 hands everything back
// to the system.
const (
	processPowerThrottling   = 4
	powerThrottlingVersion   = 1
	powerThrottlingExecSpeed = 0x1
)

type powerThrottlingState struct{ Version, ControlMask, StateMask uint32 }

var (
	kernel32       = windows.NewLazySystemDLL("kernel32.dll")
	pSetProcessInf = kernel32.NewProc("SetProcessInformation")
	pGetProcessInf = kernel32.NewProc("GetProcessInformation")

	prevClass uint32 // 0: we did not change the class
)

func setThrottling(control, state uint32) error {
	st := powerThrottlingState{powerThrottlingVersion, control, state}
	r, _, e := pSetProcessInf.Call(uintptr(windows.CurrentProcess()), processPowerThrottling,
		uintptr(unsafe.Pointer(&st)), unsafe.Sizeof(st))
	if r == 0 {
		return e
	}
	return nil
}

func boost() {
	h := windows.CurrentProcess()
	prevClass = 0
	// Only ever raise from NORMAL or lower; never lower a class somebody
	// else already set higher.
	if cur, err := windows.GetPriorityClass(h); err == nil {
		switch cur {
		case windows.NORMAL_PRIORITY_CLASS, windows.BELOW_NORMAL_PRIORITY_CLASS, windows.IDLE_PRIORITY_CLASS:
			if windows.SetPriorityClass(h, windows.ABOVE_NORMAL_PRIORITY_CLASS) == nil {
				prevClass = cur
			}
		}
	}
	_ = setThrottling(powerThrottlingExecSpeed, 0) // control execution-speed throttling, state: off
}

func restore() {
	if prevClass != 0 {
		_ = windows.SetPriorityClass(windows.CurrentProcess(), prevClass)
		prevClass = 0
	}
	_ = setThrottling(0, 0) // the system decides again
}

// current reports the priority class and the power-throttling control and
// state masks of this process (for tests).
func current() (class uint32, control, state uint32, err error) {
	h := windows.CurrentProcess()
	if class, err = windows.GetPriorityClass(h); err != nil {
		return
	}
	st := powerThrottlingState{Version: powerThrottlingVersion}
	r, _, e := pGetProcessInf.Call(uintptr(h), processPowerThrottling, uintptr(unsafe.Pointer(&st)), unsafe.Sizeof(st))
	if r == 0 {
		return class, 0, 0, e
	}
	return class, st.ControlMask, st.StateMask, nil
}
