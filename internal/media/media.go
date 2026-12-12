// Package media reads what an application is playing and drives its
// transport (play, pause, next, previous) through the Windows System Media
// Transport Controls (SMTC), the same source the volume flyout shows. It is
// used by the music player for the track title, the artist, a small album cover
// and the player's buttons.
//
// The Windows code drives the WinRT classes from pure Go through COM vtables
// (no cgo, no delegates: asynchronous operations are polled through
// IAsyncInfo). Everything that does not need Windows (matching an application
// to a session, cover re-encoding, window title parsing) is in the other files
// and is tested on every platform. If anything fails the caller falls back to
// the application name, so music never depends on this package.
package media

import (
	"errors"
	"path/filepath"
	"strings"
)

// Errors.
var (
	// ErrUnsupported: SMTC is not available (not Windows, or too old).
	ErrUnsupported = errors.New("media: system media controls are not available")
	// ErrNoSession: no media session belongs to the application.
	ErrNoSession = errors.New("media: the application has no media session")
	// ErrTimeout: Windows did not answer in time.
	ErrTimeout = errors.New("media: the system media controls did not answer")
)

// Command is a transport command.
type Command int

// Commands.
const (
	PlayPause Command = iota
	Next
	Previous
)

// Track is what a media session says it is playing.
type Track struct {
	// AppID is the session's SourceAppUserModelId.
	AppID string
	// Title and Artist are as the application reports them (unsanitized).
	Title, Artist string
	// Art is the cover as a JPEG of at most MaxArtBytes bytes and ArtSize
	// pixels square, or nil. It is only read when asked for.
	Art []byte
	// Playing is true while the session reports Playing (false for Paused,
	// Stopped and the rest).
	Playing bool
}

// Match reports whether the media session with the application user model id
// appID belongs to the program with the executable name exe ("Spotify.exe"):
// the id equals or contains the name without its extension, in any case
// ("Spotify.exe", "Chrome", "Microsoft.ZuneMusic_8wekyb3d8bbwe!App" for
// "ZuneMusic.exe"). Short names and unrelated ids do not match.
func Match(appID, exe string) bool {
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
	id := strings.ToLower(appID)
	if len(name) < 3 || id == "" {
		return false
	}
	return strings.Contains(id, name)
}
