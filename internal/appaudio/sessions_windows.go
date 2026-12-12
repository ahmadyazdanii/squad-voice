//go:build windows

package appaudio

import (
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ListSessions lists the audio sessions of every active playback device: the
// applications that have a sound stream open, with whether they play now. The
// same process on several devices is listed once (active if any is). The
// system sounds session is included, flagged System. Sessions that have
// expired are left out.
//
// It runs on a thread of its own, so it may be called from any goroutine.
func ListSessions() ([]Session, error) {
	type result struct {
		list []Session
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		// The thread is never unlocked: it ends with this goroutine, so no
		// other goroutine inherits its COM state.
		initThread()
		l, err := listSessions()
		ch <- result{l, err}
	}()
	r := <-ch
	return r.list, r.err
}

func listSessions() ([]Session, error) {
	enum, err := createEnumerator()
	if err != nil {
		return nil, err
	}
	defer enum.release()
	devs, err := enum.enumAudioEndpoints(eRender)
	if err != nil {
		return nil, err
	}
	defer devs.release()
	n, err := devs.count()
	if err != nil {
		return nil, err
	}
	byPID := map[uint32]*Session{}
	var order []uint32
	var firstErr error
	for i := 0; i < n; i++ {
		dev, err := devs.item(i)
		if err != nil {
			firstErr = err
			continue
		}
		err = collectSessions(dev, func(s Session) {
			if cur := byPID[s.PID]; cur != nil {
				cur.Active = cur.Active || s.Active
				return
			}
			byPID[s.PID] = &s
			order = append(order, s.PID)
		})
		dev.release()
		if err != nil {
			firstErr = err
		}
	}
	if len(order) == 0 && firstErr != nil {
		return nil, firstErr
	}
	out := make([]Session, 0, len(order))
	for _, pid := range order {
		out = append(out, *byPID[pid])
	}
	// Active first, then by name, so the list reads well.
	slices.SortStableFunc(out, func(a, b Session) int {
		if a.Active != b.Active {
			if a.Active {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName))
	})
	return out, nil
}

// collectSessions calls add for every live session of one playback device.
func collectSessions(dev comObj, add func(Session)) error {
	mgr, err := dev.activate(&iidIAudioSessionManager2)
	if err != nil {
		return err
	}
	defer mgr.release()
	// IAudioSessionManager2::GetSessionEnumerator is slot 5 (after
	// GetAudioSessionControl and GetSimpleAudioVolume).
	var en unsafe.Pointer
	r, _, _ := syscall.Syscall(mgr.fn(5), 2, uintptr(mgr.p), uintptr(unsafe.Pointer(&en)), 0)
	if err := hrErr("GetSessionEnumerator", r); err != nil {
		return err
	}
	list := comObj{en}
	defer list.release()
	// IAudioSessionEnumerator: GetCount is slot 3, GetSession slot 4.
	var count int32
	r, _, _ = syscall.Syscall(list.fn(3), 2, uintptr(list.p), uintptr(unsafe.Pointer(&count)), 0)
	if err := hrErr("IAudioSessionEnumerator.GetCount", r); err != nil {
		return err
	}
	for i := int32(0); i < count; i++ {
		var sc unsafe.Pointer
		r, _, _ = syscall.Syscall(list.fn(4), 3, uintptr(list.p), uintptr(i), uintptr(unsafe.Pointer(&sc)))
		if int32(r) < 0 || sc == nil {
			continue
		}
		ctl := comObj{sc}
		if s, ok := readSession(ctl); ok {
			add(s)
		}
		ctl.release()
	}
	return nil
}

// readSession reads one IAudioSessionControl through its IAudioSessionControl2
// interface. Slots: GetState 3, GetDisplayName 4, GetProcessId 14,
// IsSystemSoundsSession 15 (S_OK when it is the system sounds session).
func readSession(ctl comObj) (Session, bool) {
	c2, err := ctl.queryInterface(&iidIAudioSessionControl2)
	if err != nil {
		return Session{}, false
	}
	defer c2.release()
	var state int32
	if r, _, _ := syscall.Syscall(c2.fn(3), 2, uintptr(c2.p), uintptr(unsafe.Pointer(&state)), 0); int32(r) < 0 {
		return Session{}, false
	}
	const stateActive, stateExpired = 1, 2
	if state == stateExpired {
		return Session{}, false
	}
	var pid uint32
	if r, _, _ := syscall.Syscall(c2.fn(14), 2, uintptr(c2.p), uintptr(unsafe.Pointer(&pid)), 0); int32(r) < 0 {
		return Session{}, false
	}
	s := Session{PID: pid, Active: state == stateActive}
	if r, _, _ := syscall.Syscall(c2.fn(15), 1, uintptr(c2.p), 0, 0); r == 0 { // S_OK
		s.System = true
	}
	var name *uint16
	if r, _, _ := syscall.Syscall(c2.fn(4), 2, uintptr(c2.p), uintptr(unsafe.Pointer(&name)), 0); int32(r) >= 0 && name != nil {
		s.DisplayName = windows.UTF16PtrToString(name)
		windows.CoTaskMemFree(unsafe.Pointer(name))
	}
	if pid != 0 {
		s.Exe = exeName(pid)
	}
	if strings.HasPrefix(s.DisplayName, "@") { // a resource reference ("@%SystemRoot%\...")
		s.DisplayName = ""
	}
	if s.DisplayName == "" {
		switch {
		case s.System:
			s.DisplayName = "System sounds"
		case s.Exe != "":
			s.DisplayName = strings.TrimSuffix(s.Exe, filepath.Ext(s.Exe))
		}
	}
	return s, true
}

// exeName is the executable base name of a process ("" if it cannot be
// opened).
func exeName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH*2)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}
