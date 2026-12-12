package share

import (
	"errors"

	"squadvoice/internal/appaudio"
)

// startAudio opens the sound capture of a share that asked for sound. A
// failure leaves the share without sound and says why in Stats.
func (s *Sharer) startAudio() {
	req := s.cfg.Audio
	if req == nil {
		return
	}
	start := s.cfg.StartAudio
	if start == nil {
		start = DefaultStartAudio
	}
	snd, err := newAudioSender(s.cfg.Link, s.log, s.now, s.t0,
		func() uint8 { return uint8(s.epochAtom.Load()) }, s.audioGate)
	if err != nil {
		s.setAudioErr(err)
		return
	}
	c, err := start(*req, snd.onFrame, s.onAudioEnd)
	if err != nil {
		s.log.Warn("share sound could not start", "err", err)
		s.setAudioErr(err)
		return
	}
	s.aud, s.audCap = snd, c
	s.audOn.Store(true)
}

// audioGate says whether sound may leave now: not while the share is paused or
// ended, nor while the link is down. (A restart of the encoder does not
// matter: the sound goes on.)
func (s *Sharer) audioGate() bool {
	return !s.ended.Load() && !s.paused.Load() && !s.srcPause.Load() && s.cfg.Link.Connected()
}

// onAudioEnd runs when the sound capture ended by itself.
func (s *Sharer) onAudioEnd(err error) {
	s.log.Info("share sound ended", "err", err)
	s.setAudioErr(err)
	s.audOn.Store(false)
	s.requestAnnounce()
}

func (s *Sharer) setAudioErr(err error) {
	t := AudioErrText(err)
	s.audErr.Store(&t)
	s.audOn.Store(false)
}

// AudioErrText turns a sound capture error into words for the user.
func AudioErrText(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, appaudio.ErrUnsupported):
		return "Sound sharing needs Windows 10 version 2004 or newer."
	case errors.Is(err, appaudio.ErrTargetExited), errors.Is(err, appaudio.ErrNoSuchProcess):
		return "The program's sound is gone because it closed."
	}
	return "Sound could not be shared: " + err.Error()
}

// audioTick runs with every rate control tick: it picks the audio rate (low
// while the video is low, with hysteresis), tells the encoder the loss to
// expect, and returns the audio kbit/s that count against the budget.
func (s *Sharer) audioTick(target int, loss uint8) (kbps int) {
	a := s.aud
	if a == nil {
		return 0
	}
	switch {
	case target < audioLowEnter || (loss != 255 && loss >= 8):
		a.low.Store(true)
	case target >= audioLowExit && (loss == 255 || loss < 4):
		a.low.Store(false)
	}
	if loss == 255 {
		loss = 0
	}
	a.loss.Store(int32(loss))
	if a.sending.Load() {
		return a.bitrateKbps()
	}
	return 0
}
