// Package music is the music player of SquadVoice: one member plays the sound of
// one application to the room. The Player captures that application's sound,
// encodes it as stereo Opus music and sends it with the track information; the
// Listener receives, repairs, smooths and decodes it; the Ducker lowers it
// while people talk. The engine wires them to the network and the mixer.
//
// Like internal/share it holds no global state and talks to small interfaces
// (Link, Media, StartCapture), so everything is tested with synthetic sound
// and fakes. See docs/09-music-player.md.
package music

import (
	"time"

	"squadvoice/internal/appaudio"
	"squadvoice/internal/config"
	"squadvoice/internal/media"
	"squadvoice/internal/proto"
)

// Quality is a music rate.
type Quality uint8

// Qualities, equal to the proto values.
const (
	Low    = Quality(proto.MusicLow)
	Normal = Quality(proto.MusicNormal)
	High   = Quality(proto.MusicHigh)
)

// Bitrates of the qualities in bit/s: 96, 128 (the default) and 320 kbit/s.
const (
	LowBitrate    = 96000
	NormalBitrate = 128000
	HighBitrate   = 320000
)

// Bitrate is the Opus rate in bit/s: 96, 128 or 320 kbit/s.
func (q Quality) Bitrate() int {
	switch q {
	case Low:
		return LowBitrate
	case High:
		return HighBitrate
	}
	return NormalBitrate
}

// FromConfig maps the stored setting to a Quality.
func FromConfig(q config.MusicQuality) Quality {
	switch q {
	case config.MusicLow:
		return Low
	case config.MusicHigh:
		return High
	}
	return Normal
}

// Frame is 20 ms of captured stereo sound (1920 interleaved float32 samples).
// Samples is only valid during the call that delivers it.
type Frame struct {
	Samples []float32
	// Silent: the frame is silence (flagged by the system, or digital zeros).
	Silent bool
	// At is the approximate capture time of the first sample.
	At time.Time
}

// Capture is a running sound capture.
type Capture interface{ Stop() }

// StartCapture opens the capture of the sound of the process tree of pid. It
// delivers frames to onFrame on a thread of its own and calls onEnd (optional)
// once if the capture ends by itself (the program closed, the device failed).
// The default captures with package appaudio; tests inject a synthetic source.
type StartCapture func(pid uint32, onFrame func(Frame), onEnd func(error)) (Capture, error)

// DefaultCapture captures with appaudio (process loopback).
func DefaultCapture(pid uint32, onFrame func(Frame), onEnd func(error)) (Capture, error) {
	c, err := appaudio.Start(appaudio.Config{
		PID: pid, Mode: appaudio.IncludeProcessTree,
		OnFrame: func(f appaudio.Frame) { onFrame(Frame{Samples: f.Samples, Silent: f.Silent, At: f.At}) },
		OnState: func(s appaudio.State, err error) {
			if s == appaudio.StateEnded && onEnd != nil {
				onEnd(err)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// CaptureSupported reports whether the default capture works on this system.
func CaptureSupported() bool { return appaudio.Supported() }

// Media is what the player needs to know what plays and to drive it; the
// default is a media.Reader (system media controls).
type Media interface {
	// Now returns the track of the program with executable name exe, with its
	// cover if art is set; media.ErrNoSession if it has no media session.
	Now(exe string, art bool) (media.Track, error)
	// Control sends a transport command to the program.
	Control(exe string, cmd media.Command) error
	Close()
}

// Link is what a Player needs from the session.
type Link interface {
	SendMusicState(proto.MusicState) error
	SendMusicMeta(proto.MusicMeta) error
	// SendMusicAudioPayload sends an encoded MusicAudioC2S payload.
	SendMusicAudioPayload([]byte) error
	Connected() bool
}

// Track is what the room is told about the music besides the sound.
type Track struct {
	Title, Artist string
	// Art is a small JPEG (at most proto.MaxMusicArt bytes), nil for none.
	Art []byte
	// Version counts the tracks of a run (it wraps at 256); it changes
	// whenever the title, artist or art did.
	Version uint8
	// Known: there is a track at all (a session or a usable window title).
	Known bool
	// Playing: the program says it plays (not paused). Only meaningful with a
	// media session; false otherwise.
	Playing bool

	// sum is a hash of Art (0 for none): covers are compared by content.
	sum uint64
}
