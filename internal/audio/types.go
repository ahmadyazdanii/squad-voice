// Package audio provides WASAPI capture and render for SquadVoice: 48 kHz
// mono float32 in 20 ms (960 sample) frames, shared mode, event driven.
//
// The interfaces here are small on purpose so the engine can be tested with
// fakes. The Windows implementation lives in the *_windows.go files.
package audio

import (
	"errors"
	"fmt"
)

const (
	SampleRate   = 48000
	FrameSamples = 960 // 20 ms mono
)

// DefaultDeviceID selects the system default device and follows changes of it.
const DefaultDeviceID = ""

type Flow int

const (
	FlowCapture Flow = iota
	FlowRender
)

func (f Flow) String() string {
	if f == FlowCapture {
		return "capture"
	}
	return "render"
}

type DeviceInfo struct {
	ID        string
	Name      string
	IsDefault bool
}

type Phase int

const (
	PhaseStopped  Phase = iota
	PhaseOpening        // first attempt in progress
	PhaseRunning        // streaming
	PhaseRetrying       // device unavailable; Err says why, reopening every 500 ms
)

func (p Phase) String() string {
	return [...]string{"stopped", "opening", "running", "retrying"}[p]
}

// State is delivered to the state callback whenever it changes. The callback
// runs on the audio goroutine and must not block.
type State struct {
	Phase      Phase
	Err        error // set in PhaseRetrying
	DeviceID   string
	DeviceName string
}

func (s State) String() string {
	if s.Err != nil {
		return fmt.Sprintf("%s (%v)", s.Phase, s.Err)
	}
	return fmt.Sprintf("%s %q", s.Phase, s.DeviceName)
}

// CaptureStream delivers microphone frames. onFrame (given to the constructor)
// is called on the audio thread with a 960-sample mono frame that is only
// valid during the call; it must not block or retain the slice.
type CaptureStream interface {
	// Start begins capturing from deviceID (DefaultDeviceID for the default).
	// It returns immediately; problems surface through the state callback.
	Start(deviceID string)
	// SetDevice switches device while running.
	SetDevice(deviceID string)
	// Stop ends the stream and waits for the audio goroutine to exit.
	Stop()
	State() State
}

// RenderStream pulls playback frames. The fill callback (given to the
// constructor) must write exactly 960 mono samples into frame; it is called on
// the audio thread and must not block. The mono signal is duplicated to stereo.
type RenderStream interface {
	Start(deviceID string)
	SetDevice(deviceID string)
	Stop()
	State() State
}

// StereoRenderStream is a RenderStream that can play two different channels (the
// WASAPI Render does). After SetStereoFill, which must come before Start, the
// fill callback of the constructor is no longer called: fill is, with the left
// and the right channel of the next 20 ms (960 zeroed samples each). Streams
// without it get the mono signal duplicated to both channels.
type StereoRenderStream interface {
	RenderStream
	SetStereoFill(fill func(l, r []float32))
}

var (
	ErrNoDevice     = errors.New("no audio device available")
	ErrAccessDenied = errors.New("access to the audio device was denied (check the Windows microphone privacy settings)")
	ErrDeviceInUse  = errors.New("audio device is in use by another application in exclusive mode")
	ErrDeviceLost   = errors.New("audio device was removed or invalidated")
	ErrStalled      = errors.New("audio device stopped delivering data")
	ErrFormat       = errors.New("audio device does not support the required format")
)

// HRESULTError is a failed COM call.
type HRESULTError struct {
	Op string
	HR uint32
}

func (e *HRESULTError) Error() string {
	if c := e.Unwrap(); c != nil {
		return fmt.Sprintf("audio: %s: %v (HRESULT 0x%08X)", e.Op, c, e.HR)
	}
	return fmt.Sprintf("audio: %s: HRESULT 0x%08X", e.Op, e.HR)
}

// Unwrap maps well-known HRESULTs to the package's sentinel errors.
func (e *HRESULTError) Unwrap() error {
	switch e.HR {
	case 0x80070490: // E_NOTFOUND
		return ErrNoDevice
	case 0x80070005: // E_ACCESSDENIED
		return ErrAccessDenied
	case 0x8889000A: // AUDCLNT_E_DEVICE_IN_USE
		return ErrDeviceInUse
	case 0x88890004, 0x88890026, 0x8889000B: // DEVICE_INVALIDATED, RESOURCES_INVALIDATED, ENDPOINT_CREATE_FAILED
		return ErrDeviceLost
	case 0x88890008: // AUDCLNT_E_UNSUPPORTED_FORMAT
		return ErrFormat
	}
	return nil
}
