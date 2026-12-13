package engine

import (
	"strings"

	"squadvoice/internal/resume"
	"squadvoice/internal/screen"
)

// Prober proves that something saved before an update restart is still the
// same thing now: the window or display a share captured and the program whose
// sound is played. Without a proof nothing is resumed.
type Prober interface {
	// Process returns the program path and creation time of a running
	// process, or false if there is no such process.
	Process(pid uint32) (image string, created uint64, ok bool)
	// DescribeShare says what identifies the share source srcID (from
	// ShareSources) now. The Kind, the identity fields and nothing else of the
	// result are used. It is false when the source cannot be described well
	// enough to be recognised later.
	DescribeShare(srcID string) (resume.ShareState, bool)
	// ResolveShare returns the id of the source that is provably the one
	// described, or false.
	ResolveShare(resume.ShareState) (srcID string, ok bool)
}

// systemProber is the Windows implementation.
type systemProber struct{}

func (systemProber) Process(pid uint32) (string, uint64, bool) {
	image, created, err := screen.ProcessIdentity(pid)
	return image, created, err == nil
}

func (systemProber) DescribeShare(srcID string) (resume.ShareState, bool) {
	list, err := screen.Sources()
	if err != nil {
		return resume.ShareState{}, false
	}
	for _, s := range list {
		if s.ID != srcID {
			continue
		}
		if s.Kind == screen.KindMonitor {
			if s.Device == "" {
				return resume.ShareState{}, false
			}
			return resume.ShareState{Kind: resume.ShareMonitor, Monitor: uint64(s.Monitor), Device: s.Device, Rect: s.Rect}, true
		}
		image, created, err := screen.ProcessIdentity(s.PID)
		if err != nil || s.HWND == 0 || s.Class == "" || !strings.EqualFold(image, s.Image) {
			return resume.ShareState{}, false
		}
		return resume.ShareState{Kind: resume.ShareWindow, HWND: uint64(s.HWND), PID: s.PID,
			Image: image, ProcStart: created, Class: s.Class}, true
	}
	return resume.ShareState{}, false
}

func (systemProber) ResolveShare(t resume.ShareState) (string, bool) {
	list, err := screen.Sources()
	if err != nil {
		return "", false
	}
	switch t.Kind {
	case resume.ShareMonitor:
		// The handle may change; the device name and the place on the desktop
		// must not.
		for _, s := range list {
			if s.Kind == screen.KindMonitor && s.Device == t.Device && s.Rect == t.Rect {
				return s.ID, true
			}
		}
	case resume.ShareWindow:
		if !screen.WindowAlive(uintptr(t.HWND)) {
			return "", false
		}
		for _, s := range list {
			if s.Kind != screen.KindWindow || uint64(s.HWND) != t.HWND || s.PID != t.PID ||
				s.Class != t.Class || !strings.EqualFold(s.Image, t.Image) {
				continue
			}
			image, created, err := screen.ProcessIdentity(s.PID)
			if err != nil || created != t.ProcStart || !strings.EqualFold(image, t.Image) {
				return "", false
			}
			return s.ID, true
		}
	}
	return "", false
}
