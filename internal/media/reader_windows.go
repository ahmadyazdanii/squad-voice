//go:build windows

package media

import (
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	asyncTimeout  = 2 * time.Second
	callTimeout   = 5 * time.Second
	maxArtRead    = 2 << 20
	statusPlaying = 4 // GlobalSystemMediaTransportControlsSessionPlaybackStatus::Playing
)

// Supported reports whether the system media controls exist (Windows 10 1809
// or newer).
func Supported() bool {
	return procRoGetActivation.Find() == nil && procWindowsCreateStr.Find() == nil && windows.RtlGetVersion().BuildNumber >= 17763
}

// Reader asks the system media controls about sessions. Its calls run one at a
// time on a thread of their own, which holds the session manager.
type Reader struct {
	reqs chan func(*worker)
	quit chan struct{}
	once sync.Once
}

// Open starts a reader.
func Open() (*Reader, error) {
	if !Supported() {
		return nil, ErrUnsupported
	}
	r := &Reader{reqs: make(chan func(*worker)), quit: make(chan struct{})}
	go r.loop()
	return r, nil
}

// Close stops the reader and releases the manager.
func (r *Reader) Close() { r.once.Do(func() { close(r.quit) }) }

type worker struct{ mgr comObj }

func (r *Reader) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	if err == nil || err == syscall.Errno(1) {
		defer windows.CoUninitialize()
	}
	w := &worker{}
	for {
		select {
		case <-r.quit:
			w.mgr.release()
			return
		case f := <-r.reqs:
			f(w)
		}
	}
}

// do runs f on the worker thread and waits for it.
func (r *Reader) do(f func(*worker) error) error {
	done := make(chan error, 1)
	select {
	case r.reqs <- func(w *worker) { done <- f(w) }:
	case <-r.quit:
		return ErrUnsupported
	case <-time.After(callTimeout):
		return ErrTimeout
	}
	select {
	case err := <-done:
		return err
	case <-time.After(callTimeout):
		return ErrTimeout
	}
}

// manager returns the session manager, requesting it the first time.
func (w *worker) manager() (comObj, error) {
	if w.mgr.p != nil {
		return w.mgr, nil
	}
	name, err := windows.UTF16FromString(managerClass)
	if err != nil {
		return comObj{}, err
	}
	var h uintptr
	r, _, _ := procWindowsCreateStr.Call(uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)-1), uintptr(unsafe.Pointer(&h)))
	if err := hrErr("WindowsCreateString", r); err != nil {
		return comObj{}, err
	}
	defer procWindowsDeleteStr.Call(h)
	var f unsafe.Pointer
	r, _, _ = procRoGetActivation.Call(h, uintptr(unsafe.Pointer(&iidManagerStatics)), uintptr(unsafe.Pointer(&f)))
	if err := hrErr("RoGetActivationFactory", r); err != nil {
		return comObj{}, err
	}
	statics := comObj{f}
	defer statics.release()
	op, err := statics.obj(6, "RequestAsync")
	if err != nil {
		return comObj{}, err
	}
	defer op.release()
	if err := await(op, asyncTimeout); err != nil {
		return comObj{}, err
	}
	m, err := results(op)
	if err != nil {
		return comObj{}, err
	}
	w.mgr = m
	return m, nil
}

// sessions calls f for every media session, passing its id and the session.
func (w *worker) sessions(f func(id string, s comObj) (stop bool)) error {
	m, err := w.manager()
	if err != nil {
		return err
	}
	vec, err := m.obj(7, "GetSessions")
	if err != nil {
		w.mgr.release()
		w.mgr = comObj{}
		return err
	}
	defer vec.release()
	var n uint32
	if err := vec.call1(7, "IVectorView.get_Size", unsafe.Pointer(&n)); err != nil {
		return err
	}
	for i := uint32(0); i < min(n, 64); i++ {
		var sp unsafe.Pointer
		r, _, _ := syscall.Syscall(vec.fn(6), 3, uintptr(vec.p), uintptr(i), uintptr(unsafe.Pointer(&sp)))
		if int32(r) < 0 || sp == nil {
			continue
		}
		s := comObj{sp}
		id, _ := s.str(6, "get_SourceAppUserModelId")
		stop := f(id, s)
		s.release()
		if stop {
			break
		}
	}
	return nil
}

// track reads the properties of one session. Slots: session 7
// TryGetMediaPropertiesAsync, 9 GetPlaybackInfo; properties 6 Title, 9 Artist,
// 15 Thumbnail; playback info 7 PlaybackStatus.
func track(id string, s comObj, art bool) Track {
	t := Track{AppID: id}
	if pi, err := s.obj(9, "GetPlaybackInfo"); err == nil {
		var st int32
		if pi.call1(7, "get_PlaybackStatus", unsafe.Pointer(&st)) == nil {
			t.Playing = st == statusPlaying
		}
		pi.release()
	}
	op, err := s.obj(7, "TryGetMediaPropertiesAsync")
	if err != nil {
		return t
	}
	defer op.release()
	if await(op, asyncTimeout) != nil {
		return t
	}
	props, err := results(op)
	if err != nil || props.p == nil {
		return t
	}
	defer props.release()
	t.Title, _ = props.str(6, "get_Title")
	t.Artist, _ = props.str(9, "get_Artist")
	if art {
		if raw := readThumbnail(props); len(raw) > 0 {
			t.Art, _ = Thumbnail(raw)
		}
	}
	return t
}

// readThumbnail reads the raw cover bytes: open the stream reference, wrap the
// WinRT stream in a classic IStream (shcore) and read it synchronously.
func readThumbnail(props comObj) []byte {
	ref, err := props.obj(15, "get_Thumbnail")
	if err != nil || ref.p == nil {
		return nil
	}
	defer ref.release()
	op, err := ref.obj(6, "OpenReadAsync")
	if err != nil {
		return nil
	}
	defer op.release()
	if await(op, asyncTimeout) != nil {
		return nil
	}
	rs, err := results(op)
	if err != nil || rs.p == nil {
		return nil
	}
	defer rs.release()
	ras, err := rs.queryInterface(&iidRandomAccessStream)
	if err != nil {
		return nil
	}
	defer ras.release()
	var is unsafe.Pointer
	r, _, _ := procCreateStreamOverRA.Call(uintptr(ras.p), uintptr(unsafe.Pointer(&iidStream)), uintptr(unsafe.Pointer(&is)))
	if int32(r) < 0 || is == nil {
		return nil
	}
	stream := comObj{is}
	defer stream.release()
	var out []byte
	buf := make([]byte, 16<<10)
	for len(out) < maxArtRead {
		var got uint32
		r, _, _ := syscall.Syscall6(stream.fn(3), 4, uintptr(stream.p), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&got)), 0, 0)
		if int32(r) < 0 || got == 0 {
			break
		}
		out = append(out, buf[:got]...)
	}
	return out
}

// Sessions lists every media session with its current track (without covers).
func (r *Reader) Sessions() ([]Track, error) {
	var out []Track
	err := r.do(func(w *worker) error {
		return w.sessions(func(id string, s comObj) bool {
			out = append(out, track(id, s, false))
			return false
		})
	})
	return out, err
}

// Now returns the track of the session of the program with executable name
// exe, with its cover if art is set. ErrNoSession if it has none.
func (r *Reader) Now(exe string, art bool) (Track, error) {
	var t Track
	found := false
	err := r.do(func(w *worker) error {
		return w.sessions(func(id string, s comObj) bool {
			if !Match(id, exe) {
				return false
			}
			t, found = track(id, s, art), true
			return true
		})
	})
	if err == nil && !found {
		err = ErrNoSession
	}
	return t, err
}

// Control sends a transport command to the program's session (slots 20
// TryTogglePlayPauseAsync, 16 TrySkipNextAsync, 17 TrySkipPreviousAsync).
func (r *Reader) Control(exe string, cmd Command) error {
	slot := map[Command]int{PlayPause: 20, Next: 16, Previous: 17}[cmd]
	if slot == 0 {
		return nil
	}
	found := false
	err := r.do(func(w *worker) error {
		var ferr error
		err := w.sessions(func(id string, s comObj) bool {
			if !Match(id, exe) {
				return false
			}
			found = true
			op, err := s.obj(slot, "Try...Async")
			if err != nil {
				ferr = err
				return true
			}
			ferr = await(op, asyncTimeout)
			op.release()
			return true
		})
		if err != nil {
			return err
		}
		return ferr
	})
	if err == nil && !found {
		err = ErrNoSession
	}
	return err
}
