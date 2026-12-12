// Package share runs the two halves of SquadVoice screen sharing on a client:
// the Sharer (capture, encode, packetize, pace, rate control) and the Viewer
// (reassemble, repair, decode, convert for display). It sits between the
// client session (transport) and the engine (policy and UI state) and holds
// no global state.
//
// Everything platform specific is behind small interfaces (Source, Encoder,
// Decoder, Link) so the logic is tested with synthetic frames and fakes; the
// defaults use Windows.Graphics.Capture and Media Foundation.
package share

import (
	"errors"
	"image"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/screen"
	"squadvoice/internal/vcodec"
)

// EndReason says why a share ended. EndUser is the user's own stop.
type EndReason int

// End reasons.
const (
	EndNone EndReason = iota
	EndUser
	EndSourceClosed  // the shared window or display went away
	EndNotAllowed    // host policy forbids sharing
	EndBusy          // the room already has the maximum number of sharers
	EndStoppedByHost // the host stopped this share
	EndServerMuted   // a server-muted user cannot share
	EndError         // capture or encoder failure (see the error)
	EndUnsupported   // the server cannot relay shares
	EndDisconnected  // the session ended
)

// Text turns a reason into a message for the user.
func (r EndReason) Text() string {
	switch r {
	case EndSourceClosed:
		return "The shared window was closed, so sharing stopped."
	case EndNotAllowed:
		return "The host does not allow you to share your screen."
	case EndBusy:
		return "Two people are already sharing. Try again when one of them stops."
	case EndStoppedByHost:
		return "The host stopped your screen share."
	case EndServerMuted:
		return "You are muted by the host, so you cannot share your screen."
	case EndError:
		return "Screen sharing stopped because of a problem."
	case EndUnsupported:
		return "This room's host does not support screen sharing."
	}
	return ""
}

// ReasonFromCaps maps the reason of a Caps message to an EndReason.
func ReasonFromCaps(r uint8) EndReason {
	switch r {
	case proto.ShareNotAllowed:
		return EndNotAllowed
	case proto.ShareBusy:
		return EndBusy
	case proto.ShareStoppedByHost:
		return EndStoppedByHost
	case proto.ShareServerMuted:
		return EndServerMuted
	}
	return EndNone
}

// Errors.
var (
	// ErrNoSource is returned when a source id does not exist (any more).
	ErrNoSource = errors.New("share: the source is not available")
	// ErrStopped is returned by calls on a stopped Sharer or Viewer.
	ErrStopped = errors.New("share: stopped")
)

// Link is what a Sharer needs from the session.
type Link interface {
	SendShareState(proto.ShareState) error
	SendVideoPayload([]byte) error
	// SendShareAudioPayload sends an encoded ShareAudioC2S payload (share sound).
	SendShareAudioPayload([]byte) error
	// RTT is the smoothed round trip time to the server (0 if unknown).
	RTT() time.Duration
	Connected() bool
}

// ViewerLink is what a Viewer needs from the session.
type ViewerLink interface {
	SendWatch(sharer uint8, on bool) error
	SendViewerFeedback(proto.ViewerFeedback) error
	RTT() time.Duration
	Connected() bool
}

// Encoder is the part of vcodec.Encoder a Sharer uses.
type Encoder interface {
	Info() vcodec.EncoderInfo
	RequestKeyframe()
	SetBitrate(bps int) error
	EncodeNV12(nv12 []byte, ts time.Duration) ([]vcodec.Packet, error)
	EncodeFrame(f *screen.Frame, ts time.Duration) ([]vcodec.Packet, error)
	Close()
}

// Decoder is the part of vcodec.Decoder a Viewer uses.
type Decoder interface {
	Decode(au []byte, fn func(*vcodec.Frame)) error
	Reset() error
	Close()
}

// NewEncoder opens an encoder; the default is vcodec.NewEncoder.
type NewEncoder func(vcodec.EncoderConfig) (Encoder, error)

// NewDecoder opens a decoder; the default is vcodec.NewDecoder.
type NewDecoder func() (Decoder, error)

func defaultEncoder(c vcodec.EncoderConfig) (Encoder, error) {
	e, err := vcodec.NewEncoder(c)
	if err != nil {
		return nil, err
	}
	return e, nil
}

func defaultDecoder() (Decoder, error) {
	d, err := vcodec.NewDecoder()
	if err != nil {
		return nil, err
	}
	return d, nil
}

// SourceKind tells windows from displays.
type SourceKind int

// Source kinds.
const (
	KindWindow SourceKind = iota
	KindScreen
)

// SourceInfo describes something that can be shared.
type SourceInfo struct {
	ID      string
	Kind    SourceKind
	Name    string // window title or display label
	Exe     string // executable name (windows)
	PID     uint32 // owning process (windows; 0 for displays and when unknown)
	Primary bool   // the primary display
	W, H    int    // current size in pixels (0 if unknown)
}

// Frame is one captured picture handed to the encoder. Exactly one of GPU and
// NV12 is set. It is only valid during the OnFrame call that delivers it.
type Frame struct {
	W, H     int
	Repeat   bool // the previous picture again (static source)
	Captured time.Time
	GPU      *screen.Frame // GPU texture (hardware path)
	NV12     []byte        // packed NV12 (software path, tests)
}

// CaptureOptions configure a capture.
type CaptureOptions struct {
	// MaxW, MaxH bound the output size (aspect kept, never upscaled).
	MaxW, MaxH int
	FPS        int
	Cursor     bool
}

// CaptureHandler receives capture output. Both callbacks run on the capture
// thread and must not block for long.
type CaptureHandler struct {
	OnFrame func(*Frame)
	// OnState reports that the source is paused (minimized), running again or
	// ended (closed); err may carry the cause.
	OnState func(screen.State, error)
}

// Capture is a running capture.
type Capture interface {
	// Stop ends the capture and waits for the capture thread. It must not be
	// called from OnFrame.
	Stop()
	// Size is the output size of the frames.
	Size() (w, h int)
	// Device is the D3D11 device that owns GPU frames (nil for CPU frames).
	Device() *screen.Device
}

// Source is one chosen thing to share.
type Source interface {
	Info() SourceInfo
	// Size is the current native size of the source (0, 0 if unknown).
	Size() (w, h int)
	Start(CaptureOptions, CaptureHandler) (Capture, error)
}

// Backend lists and opens sources.
type Backend interface {
	Sources() ([]SourceInfo, error)
	Open(id string) (Source, error)
}

// Previewer is implemented by backends that can show what a source looks
// like: a picture of it and the icon of its program. The pictures are made on
// request, kept by the caller only while the picker is open, and never stored
// or sent.
type Previewer interface {
	Thumbnail(id string, maxW, maxH int) (*image.RGBA, error)
	Icon(id string, size int) (*image.RGBA, error)
}

// SharerStats is a snapshot of a running share.
type SharerStats struct {
	Active, Paused bool
	Source         SourceInfo
	// W, H, FPS are the encoder size and the target frame rate in effect.
	W, H, FPS int
	// Kbps is the measured encoded rate over the last seconds; TargetKbps is
	// what the rate control asks of the encoder.
	Kbps, TargetKbps int
	Viewers          int
	// LossPct is the worst loss the server reported (-1 unknown).
	LossPct int
	Encoder vcodec.EncoderInfo
	Quality uint8
	// Frames, Keyframes count encoded pictures sent; Restarts the encoder
	// restarts after a resolution change; QueueMs is the pacer backlog.
	Frames, Keyframes, Restarts uint64
	QueueMs                     int
	Idle                        bool // nobody watches: sending a trickle only
	// Audio: the share carries sound now. AudioKbps is the sound rate in use,
	// AudioErr says in words why a requested sound is not there ("" if it is).
	Audio     bool
	AudioKbps int
	AudioErr  string
	End       EndReason
	Err       error
}

// ViewerState is what the viewer window shows.
type ViewerState int

// Viewer states.
const (
	ViewerWaiting ViewerState = iota // no picture yet
	ViewerLive
	ViewerPaused // the sharer paused
	ViewerPoor   // pictures stall or much is lost
	ViewerEnded  // the sharer stopped
)

func (s ViewerState) String() string {
	return [...]string{"waiting", "live", "paused", "poor", "ended"}[s]
}

// ViewerStats is a snapshot of a watched stream.
type ViewerStats struct {
	State ViewerState
	// W, H are the size of the decoded picture; FPS and Kbps what arrives.
	W, H      int
	FPS       float64
	Kbps      int
	LossPct   int // before repair; -1 unknown
	LatencyMs int
	// Frames counts decoded pictures; KeyframeRequests the requests sent.
	Frames, KeyframeRequests uint64
	DecodeErrors             uint64
	// Repaired counts packets that arrived after a NACK; PacketsLost those
	// given up.
	Repaired, PacketsLost uint64
}
