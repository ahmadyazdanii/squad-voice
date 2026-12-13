package config

import (
	"encoding/json"
)

// Music player settings (see docs/09-music-player.md).

// MusicQuality is the stereo Opus rate of the music you play, as stored in
// the file. Unknown values read as "" and clamp to normal.
type MusicQuality string

// Music qualities: 96, 128 and 320 kbit/s.
const (
	MusicLow    MusicQuality = "low"
	MusicNormal MusicQuality = "normal"
	MusicHigh   MusicQuality = "high"
)

// UnmarshalJSON never fails: a value that is not a string reads as "".
func (q *MusicQuality) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = ""
	}
	*q = MusicQuality(s)
	return nil
}

// Valid reports whether q is one of the known qualities.
func (q MusicQuality) Valid() bool { return q.valid() }

func (q MusicQuality) valid() bool { return q == MusicLow || q == MusicNormal || q == MusicHigh }

// Kbps is the bitrate of the quality.
func (q MusicQuality) Kbps() int {
	switch q {
	case MusicLow:
		return 96
	case MusicHigh:
		return 320
	}
	return 128
}

// MusicPrefKey is the key of the Music player's playback preference (volume
// and mute) in Settings.Users for a host. The leading control character cannot
// occur in a sanitized user name, so it never collides with a person. The
// "bot" in it is the feature's old name; it stays so that saved settings
// still read.
func MusicPrefKey(hostKey [32]byte) string {
	return UserKey(hostKey, "\x01bot")
}
