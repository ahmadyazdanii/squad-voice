package music

import (
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/media"
	"squadvoice/internal/proto"
)

// Timing and sizes of the player.
const (
	// dtxAfter is how many consecutive silent frames (one second) pass before
	// the player stops sending and flags the last frame.
	dtxAfter = 50
	// maxAge bounds how far back a frame's capture time may lie.
	maxAge = 200 * time.Millisecond
	// ringFrames is how many sent frames are kept for NACKs (2.5 s).
	ringFrames = 128
	// maxResend bounds the frames sent again for one NACK.
	maxResend = proto.MaxMusicNacks
	// artPace is the pause between art chunks (the server allows 30 a second).
	artPace = 40 * time.Millisecond
	// artRetries: how often the cover is looked for again while it is missing.
	artRetries = 3
)

// ErrNoCapture is returned when no capture could be opened.
var ErrNoCapture = errors.New("music: no capture")

// PlayerConfig configures a Player.
type PlayerConfig struct {
	Link Link
	// PID is the process whose sound is played (its tree), Exe its executable
	// name (matches the media session) and App the name shown to the room.
	PID     uint32
	Exe     string
	App     string
	Quality Quality
	// Epoch identifies this run to the server and the listeners.
	Epoch uint8
	// Capture defaults to DefaultCapture, Media to none (the app name only).
	Capture StartCapture
	Media   Media
	// WindowTitle returns the title of the program's main window, the fallback
	// for the track when it has no media session (optional).
	WindowTitle func() string
	// Tick is the period of the state refresh and the track poll (default 1 s).
	Tick time.Duration
	Now  func() time.Time
	// OnEnd is called once, off the capture thread, if the capture ended by
	// itself. OnChange is called when the track or the state changed.
	OnEnd    func(error)
	OnChange func()
	Logger   *slog.Logger
}

// Player plays the sound of one application to the room.
type Player struct {
	cfg PlayerConfig
	log *slog.Logger
	now func() time.Time
	t0  time.Time

	cap  Capture
	stop chan struct{}
	done chan struct{}
	once sync.Once

	// Capture thread.
	enc    *codec.MusicEncoder
	seq    uint16
	silent int
	inDTX  bool
	pkt    [codec.MaxPacketBytes]byte
	buf    [proto.MusicAudioC2SHeaderLen + proto.MaxMusicAudio]byte

	ringMu sync.Mutex
	ring   [ringFrames]ringFrame

	sentFrames atomic.Uint64
	sentBytes  atomic.Uint64
	resent     atomic.Uint64
	encErrs    atomic.Uint64
	sending    atomic.Bool // sound is going out now (not in DTX)
	lastSend   atomic.Int64

	mu    sync.Mutex
	track Track
	ver   uint8
	err   error
}

type ringFrame struct {
	seq   uint16
	valid bool
	n     int
	data  [proto.MusicAudioC2SHeaderLen + proto.MaxMusicAudio]byte
}

// StartPlayer opens the capture and begins sending.
func StartPlayer(cfg PlayerConfig) (*Player, error) {
	if cfg.Capture == nil {
		cfg.Capture = DefaultCapture
	}
	if cfg.Tick <= 0 {
		cfg.Tick = time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	cfg.App = proto.SanitizeText(cfg.App, proto.MaxMusicApp)
	enc, err := codec.NewMusicEncoder()
	if err != nil {
		return nil, err
	}
	if err := enc.Apply(codec.MusicSettings{Bitrate: cfg.Quality.Bitrate()}); err != nil {
		return nil, err
	}
	p := &Player{cfg: cfg, log: cfg.Logger, now: cfg.Now, t0: cfg.Now(), enc: enc,
		stop: make(chan struct{}), done: make(chan struct{})}
	c, err := cfg.Capture(cfg.PID, p.onFrame, p.onEnd)
	if err != nil {
		return nil, err
	}
	p.cap = c
	p.sendState(true)
	go p.run()
	return p, nil
}

// state is the announcement of this run.
func (p *Player) state(active bool) proto.MusicState {
	st := proto.MusicState{Epoch: p.cfg.Epoch, Quality: uint8(p.cfg.Quality), App: p.cfg.App}
	if active {
		st.Flags = proto.MusicActive
	}
	return st
}

func (p *Player) sendState(active bool) {
	if p.cfg.Link.Connected() {
		_ = p.cfg.Link.SendMusicState(p.state(active))
	}
}

// Stop ends the music. The server is told three times, so it ends even if a
// packet is lost. Stop waits for the player's goroutine.
func (p *Player) Stop() {
	p.once.Do(func() {
		close(p.stop)
		p.cap.Stop()
		<-p.done
		for i := 0; i < 3; i++ {
			_ = p.cfg.Link.SendMusicState(p.state(false))
		}
	})
}

// onEnd runs on the capture thread when the capture ended by itself.
func (p *Player) onEnd(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
	p.sending.Store(false)
	if f := p.cfg.OnEnd; f != nil {
		go f(err)
	}
}

// Err is why the capture ended by itself, or nil.
func (p *Player) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// onFrame encodes and sends one 20 ms frame, on the capture thread.
func (p *Player) onFrame(f Frame) {
	if len(f.Samples) != codec.MusicFrameValues {
		return
	}
	if !p.cfg.Link.Connected() {
		p.inDTX, p.silent = true, 0
		p.sending.Store(false)
		return
	}
	silent := f.Silent || codec.DigitalSilence(f.Samples)
	if silent {
		p.silent++
		if p.inDTX {
			return
		}
	} else {
		p.silent = 0
		p.inDTX = false
	}
	dtx := silent && p.silent >= dtxAfter
	n, err := p.enc.Encode(f.Samples, p.pkt[:])
	if err != nil {
		p.encErrs.Add(1)
		return
	}
	age := min(max(time.Since(f.At), 0), maxAge)
	h := proto.MusicAudioHeader{Epoch: p.cfg.Epoch, Seq: p.seq, TS: uint32((p.now().Sub(p.t0) - age).Milliseconds())}
	if dtx {
		h.Flags = proto.MusicDTX
		p.inDTX = true
	}
	pl := proto.AppendMusicAudioC2S(p.buf[:0], h, p.pkt[:n])
	p.remember(h.Seq, pl)
	if err := p.cfg.Link.SendMusicAudioPayload(pl); err != nil {
		return
	}
	p.seq++
	p.sentFrames.Add(1)
	p.sentBytes.Add(uint64(n))
	p.lastSend.Store(p.now().UnixNano())
	p.sending.Store(!dtx)
}

// remember keeps a sent frame for NACKs.
func (p *Player) remember(seq uint16, pl []byte) {
	p.ringMu.Lock()
	r := &p.ring[seq%ringFrames]
	r.seq, r.valid, r.n = seq, true, copy(r.data[:], pl)
	p.ringMu.Unlock()
}

// Resend sends the frames of a NACK again (the server asks for frames the
// uplink lost). Frames of another epoch or no longer kept are ignored.
func (p *Player) Resend(n proto.MusicNack) {
	if n.Epoch != p.cfg.Epoch {
		return
	}
	var scratch [proto.MusicAudioC2SHeaderLen + proto.MaxMusicAudio]byte
	for i, seq := range n.Seqs {
		if i >= maxResend {
			break
		}
		p.ringMu.Lock()
		r := &p.ring[seq%ringFrames]
		ok := r.valid && r.seq == seq
		var pl []byte
		if ok {
			pl = scratch[:copy(scratch[:], r.data[:r.n])]
		}
		p.ringMu.Unlock()
		if ok && p.cfg.Link.SendMusicAudioPayload(pl) == nil {
			p.resent.Add(1)
		}
	}
}

// Control sends a transport command to the program (it needs a media session).
func (p *Player) Control(cmd media.Command) error {
	if p.cfg.Media == nil {
		return media.ErrUnsupported
	}
	return p.cfg.Media.Control(p.cfg.Exe, cmd)
}

// run refreshes the state, polls the track and sends changes.
func (p *Player) run() {
	defer close(p.done)
	t := time.NewTicker(p.cfg.Tick)
	defer t.Stop()
	var key string
	retries := 0
	p.poll(&key, &retries)
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.sendState(true)
			p.poll(&key, &retries)
		}
	}
}

// poll reads the track and, when it changed, sends it. The cover is read when
// the track changes, and a few more times while it is missing (some players
// publish it a moment late).
func (p *Player) poll(key *string, retries *int) {
	tr := p.readTrack(false)
	k := tr.Title + "\x00" + tr.Artist
	if k != *key {
		*key, *retries = k, artRetries
	}
	old := p.current()
	if tr.Known && p.cfg.Media != nil && *retries > 0 {
		if full := p.readTrack(true); full.Known {
			tr = full
		}
		if len(tr.Art) > 0 {
			*retries = 0
		} else {
			*retries--
		}
	}
	if tr.Known && len(tr.Art) == 0 && tr.Title == old.Title && tr.Artist == old.Artist {
		tr.Art = old.Art
	}
	p.mu.Lock()
	newTrack := tr.Title != p.track.Title || tr.Artist != p.track.Artist || len(tr.Art) != len(p.track.Art) || tr.Known != p.track.Known
	playingChanged := tr.Playing != p.track.Playing
	if newTrack {
		p.ver++
		tr.Version = p.ver
		p.track = tr
	} else {
		p.track.Playing = tr.Playing
	}
	cur := p.track
	p.mu.Unlock()
	if !newTrack && !playingChanged {
		return
	}
	if f := p.cfg.OnChange; f != nil {
		f()
	}
	if newTrack && cur.Known {
		p.sendTrack(cur)
	}
}

// readTrack reads the track from the media session, or else the window title.
func (p *Player) readTrack(art bool) Track {
	var t Track
	if p.cfg.Media != nil {
		if mt, err := p.cfg.Media.Now(p.cfg.Exe, art); err == nil && (mt.Title != "" || mt.Artist != "") {
			t = Track{Title: mt.Title, Artist: mt.Artist, Art: mt.Art, Known: true, Playing: mt.Playing}
			if len(t.Art) > proto.MaxMusicArt {
				t.Art = nil
			}
			return t
		}
	}
	if p.cfg.WindowTitle != nil {
		if title, artist, ok := media.FromWindowTitle(p.cfg.Exe, p.cfg.WindowTitle()); ok {
			t = Track{Title: title, Artist: artist, Known: true}
		}
	}
	return t
}

// current returns the track last sent.
func (p *Player) current() Track {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.track
}

// Track is the track of the music now.
func (p *Player) Track() Track { return p.current() }

// App is the name shown to the room.
func (p *Player) App() string { return p.cfg.App }

// sendTrack sends the text of a track and then its cover, paced.
func (p *Player) sendTrack(t Track) {
	chunks := SplitArt(t.Art)
	txt := proto.MusicMeta{Epoch: p.cfg.Epoch, Version: t.Version, Kind: proto.MetaText,
		Title: proto.SanitizeText(t.Title, proto.MaxMusicTitle), Artist: proto.SanitizeText(t.Artist, proto.MaxMusicArtist)}
	if len(chunks) > 0 {
		txt.ArtChunks, txt.ArtLen = uint8(len(chunks)), uint16(len(t.Art))
	}
	if !p.cfg.Link.Connected() || p.cfg.Link.SendMusicMeta(txt) != nil {
		return
	}
	for i, c := range chunks {
		select {
		case <-p.stop:
			return
		case <-time.After(artPace):
		}
		_ = p.cfg.Link.SendMusicMeta(proto.MusicMeta{Epoch: p.cfg.Epoch, Version: t.Version, Kind: proto.MetaArt,
			ArtIdx: uint8(i), ArtChunks: uint8(len(chunks)), Data: c})
	}
}

// PlayerStats is a snapshot of a player.
type PlayerStats struct {
	Frames, Bytes, Resent, EncodeErrors uint64
	// Sending: sound is going out now (false in a pause, DTX).
	Sending bool
	// Kbps is the average rate while sending, over the run.
	Kbps  int
	Track Track
	Err   error
}

// Stats returns a snapshot.
func (p *Player) Stats() PlayerStats {
	st := PlayerStats{Frames: p.sentFrames.Load(), Bytes: p.sentBytes.Load(), Resent: p.resent.Load(),
		EncodeErrors: p.encErrs.Load(), Sending: p.sending.Load() && p.now().UnixNano()-p.lastSend.Load() < int64(time.Second),
		Track: p.Track(), Err: p.Err()}
	if st.Frames > 0 {
		st.Kbps = int(st.Bytes * 8 * 50 / 1000 / st.Frames)
	}
	return st
}
