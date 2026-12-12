package ui

import (
	"errors"
	"image"
	"sync"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/media"
)

// musicFake is the music part of fakeBackend: the apps of the picker and a log
// of what the UI asked for.
type musicFake struct {
	mu      sync.Mutex
	apps    []engine.MusicApp
	icons   map[uint32]*image.RGBA
	started []uint32
	startFn func(pid uint32) error
	calls   []string
	vol     []int
	muted   []bool
}

func (m *musicFake) log(s string) { m.mu.Lock(); m.calls = append(m.calls, s); m.mu.Unlock() }

func (m *musicFake) called() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

func (f *fakeBackend) MusicApps() ([]engine.MusicApp, error) {
	f.music.mu.Lock()
	defer f.music.mu.Unlock()
	return f.music.apps, nil
}
func (f *fakeBackend) MusicIcon(app engine.MusicApp, size int) (*image.RGBA, error) {
	f.music.mu.Lock()
	defer f.music.mu.Unlock()
	if p, ok := f.music.icons[app.PID]; ok {
		return p, nil
	}
	return nil, errors.New("no icon")
}
func (f *fakeBackend) StartMusic(pid uint32) error {
	f.music.mu.Lock()
	f.music.started = append(f.music.started, pid)
	fn := f.music.startFn
	f.music.mu.Unlock()
	if fn != nil {
		return fn(pid)
	}
	return nil
}
func (f *fakeBackend) StopMusic()       { f.music.log("stop") }
func (f *fakeBackend) DismissMusicEnd() { f.music.log("dismiss") }
func (f *fakeBackend) MusicControl(c media.Command) {
	f.music.log([...]string{"playpause", "next", "previous"}[c])
}
func (f *fakeBackend) SetMusicDucking(on bool) {
	f.music.log(map[bool]string{true: "duck on", false: "duck off"}[on])
}
func (f *fakeBackend) SetMusicQuality(q config.MusicQuality) { f.music.log("quality " + string(q)) }
func (f *fakeBackend) StopUserMusic(uid uint8) error {
	f.music.log("stop user " + strconvI(int(uid)))
	return nil
}
func (f *fakeBackend) SetMusicPolicy(p config.SharePolicy) { f.music.log("policy " + string(p)) }
func (f *fakeBackend) SetMusicVolume(p int) {
	f.music.mu.Lock()
	f.music.vol = append(f.music.vol, p)
	f.music.mu.Unlock()
	f.snap.Music.Percent = p
}
func (f *fakeBackend) SetMusicMuted(m bool) {
	f.music.mu.Lock()
	f.music.muted = append(f.music.muted, m)
	f.music.mu.Unlock()
	f.snap.Music.Muted = m
}
