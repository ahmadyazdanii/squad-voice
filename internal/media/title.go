package media

import (
	"path/filepath"
	"strings"
)

// FromWindowTitle is the fallback when an application has no media session: it
// reads a track from the title of the program's main window. Spotify shows
// "Artist - Title" while it plays and "Spotify" or "Spotify Premium" when idle;
// browsers show the page title followed by the browser name. ok is false when
// the title says nothing about a track.
func FromWindowTitle(exe, title string) (track, artist string, ok bool) {
	title = strings.TrimSpace(title)
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
	if title == "" {
		return "", "", false
	}
	switch name {
	case "spotify":
		switch strings.ToLower(title) {
		case "spotify", "spotify free", "spotify premium":
			return "", "", false
		}
		if a, t, found := strings.Cut(title, " - "); found && a != "" && t != "" {
			return t, a, true
		}
		return title, "", true
	case "chrome", "msedge", "firefox", "brave", "opera", "vivaldi":
		for _, suf := range []string{" - Google Chrome", " - Microsoft Edge", " - Mozilla Firefox", " - Brave", " - Opera", " - Vivaldi", " — Mozilla Firefox"} {
			title = strings.TrimSuffix(title, suf)
		}
		for _, site := range []string{" - YouTube", " | SoundCloud", " - SoundCloud", " - YouTube Music", " - Spotify", " | Bandcamp"} {
			title = strings.TrimSuffix(title, site)
		}
		title = strings.TrimSpace(title)
		if title == "" || strings.EqualFold(title, "new tab") {
			return "", "", false
		}
		return title, "", true
	}
	return title, "", true
}
