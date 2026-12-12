package codec

import (
	"fmt"
	"math"

	"github.com/thesyncim/gopus"
)

// Stereo music codec for screen share sound. It is separate from the voice
// Encoder and Decoder (mono, VoIP, CBR) which it leaves untouched: 48 kHz
// stereo, application AUDIO, 20 ms frames, constrained VBR at about 96 kbit/s
// with in-band FEC. Samples are interleaved L R L R ... float32.

const (
	// MusicChannels is the channel count of the music codec.
	MusicChannels = 2
	// MusicFrameValues is the length of one 20 ms frame of interleaved stereo.
	MusicFrameValues = FrameSamples * MusicChannels
	// MusicBitrate is the normal target rate, MusicBitrateLow the one used
	// while the video rate control is in a low state.
	// They are the rates of the sound of a screen share; the music player
	// chooses its own (see internal/music).
	MusicBitrate    = 96000
	MusicBitrateLow = 64000
	// MaxMusicPacketBytes is the dst size for Encode of the music player, whose
	// rate goes up to 320 kbit/s (about 800 bytes per frame on average). The
	// encoder never writes more than len(dst), so it also bounds the packets.
	// It equals proto.MaxMusicAudio.
	MaxMusicPacketBytes = 1000
	// DigitalSilenceLevel is the peak below which a frame counts as digital
	// silence (half a 16-bit step).
	DigitalSilenceLevel = 1.0 / 65536
)

// MusicSettings are the music encoder parameters that change while running.
type MusicSettings struct {
	Bitrate int  // bit/s, constrained VBR; 0 means MusicBitrate
	FEC     bool // in-band FEC (LBRR)
	LossPct int  // expected packet loss hint, 0..100; only used with FEC
}

// MusicEncoder encodes stereo frames. It is not safe for concurrent use.
type MusicEncoder struct {
	enc *gopus.Encoder
	cur MusicSettings
}

// NewMusicEncoder returns a stereo encoder at MusicBitrate with FEC on (loss
// hint 5%).
func NewMusicEncoder() (*MusicEncoder, error) {
	e, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  SampleRate,
		Channels:    MusicChannels,
		Application: gopus.ApplicationAudio,
	})
	if err != nil {
		return nil, err
	}
	if err := e.SetFrameSize(FrameSamples); err != nil {
		return nil, err
	}
	if err := e.SetBitrateMode(gopus.BitrateModeCVBR); err != nil {
		return nil, err
	}
	if err := e.SetSignal(gopus.SignalMusic); err != nil {
		return nil, err
	}
	if err := e.SetComplexity(9); err != nil {
		return nil, err
	}
	m := &MusicEncoder{enc: e, cur: MusicSettings{Bitrate: -1, LossPct: -1}}
	if err := m.Apply(MusicSettings{Bitrate: MusicBitrate, FEC: true, LossPct: 5}); err != nil {
		return nil, err
	}
	return m, nil
}

// Apply changes the encoder settings; only what differs is touched.
func (m *MusicEncoder) Apply(s MusicSettings) error {
	if s.Bitrate == 0 {
		s.Bitrate = MusicBitrate
	}
	if !s.FEC {
		s.LossPct = 0
	} else if s.LossPct < minLBRRHint {
		s.LossPct = minLBRRHint
	}
	if s.Bitrate != m.cur.Bitrate {
		if err := m.enc.SetBitrate(s.Bitrate); err != nil {
			return err
		}
		m.cur.Bitrate = s.Bitrate
	}
	if s.FEC != m.cur.FEC || m.cur.LossPct < 0 {
		mode := gopus.InBandFECDisabled
		if s.FEC {
			mode = gopus.InBandFECEnabled
		}
		if err := m.enc.SetInBandFEC(mode); err != nil {
			return err
		}
		m.cur.FEC = s.FEC
	}
	if s.LossPct != m.cur.LossPct {
		if err := m.enc.SetPacketLoss(s.LossPct); err != nil {
			return err
		}
		m.cur.LossPct = s.LossPct
	}
	return nil
}

// Current returns the settings in effect.
func (m *MusicEncoder) Current() MusicSettings { return m.cur }

// Encode encodes one 20 ms frame of interleaved stereo (MusicFrameValues
// samples) into dst, and returns the packet length. dst should be
// MaxPacketBytes long (MaxMusicPacketBytes above 128 kbit/s); the packet never
// exceeds len(dst).
func (m *MusicEncoder) Encode(pcm []float32, dst []byte) (n int, err error) {
	if len(pcm) != MusicFrameValues {
		return 0, ErrFrameSize
	}
	defer func() {
		if r := recover(); r != nil {
			m.enc.Reset()
			n, err = 0, fmt.Errorf("%w: panic: %v", ErrEncoder, r)
		}
	}()
	return m.enc.Encode(pcm, dst)
}

// Reset clears the encoder state (at the start of a new run of sound).
func (m *MusicEncoder) Reset() { m.enc.Reset() }

// MusicDecoder decodes stereo frames. It is not safe for concurrent use.
type MusicDecoder struct {
	dec *gopus.Decoder
}

// NewMusicDecoder returns a stereo decoder.
func NewMusicDecoder() (*MusicDecoder, error) {
	d, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(SampleRate, MusicChannels))
	if err != nil {
		return nil, err
	}
	return &MusicDecoder{dec: d}, nil
}

func (d *MusicDecoder) run(pkt []byte, pcm []float32, fec bool) (err error) {
	if len(pcm) != MusicFrameValues {
		return ErrFrameSize
	}
	defer func() {
		if r := recover(); r != nil {
			d.dec.Reset()
			clear(pcm)
			err = fmt.Errorf("%w: panic: %v", ErrDecoder, r)
		}
	}()
	var n int
	if fec {
		n, err = d.dec.DecodeWithFEC(pkt, pcm, true)
	} else {
		n, err = d.dec.Decode(pkt, pcm)
	}
	if err != nil {
		d.dec.Reset()
		clear(pcm)
		return fmt.Errorf("%w: %v", ErrDecoder, err)
	}
	if n != FrameSamples {
		d.dec.Reset()
		clear(pcm)
		return fmt.Errorf("%w: got %d samples", ErrDecoder, n)
	}
	return nil
}

// Decode decodes pkt into pcm (MusicFrameValues interleaved samples).
func (d *MusicDecoder) Decode(pkt []byte, pcm []float32) error {
	if len(pkt) == 0 {
		return ErrDecoder
	}
	return d.run(pkt, pcm, false)
}

// DecodeFEC recovers the frame that preceded nextPkt (the lost one) from the
// in-band FEC data of nextPkt, or conceals it if there is none. nextPkt must
// still be passed to Decode afterwards.
func (d *MusicDecoder) DecodeFEC(nextPkt []byte, pcm []float32) error {
	if len(nextPkt) == 0 {
		return ErrDecoder
	}
	return d.run(nextPkt, pcm, true)
}

// PLC conceals one lost frame without any packet.
func (d *MusicDecoder) PLC(pcm []float32) error { return d.run(nil, pcm, false) }

// HasFEC reports whether pkt carries in-band FEC data.
func (d *MusicDecoder) HasFEC(pkt []byte) bool { return HasFEC(pkt) }

// Reset clears the decoder state.
func (d *MusicDecoder) Reset() { d.dec.Reset() }

// DigitalSilence reports whether every sample of pcm is below
// DigitalSilenceLevel (a NaN counts as sound).
func DigitalSilence(pcm []float32) bool {
	for _, v := range pcm {
		if !(math.Abs(float64(v)) < DigitalSilenceLevel) {
			return false
		}
	}
	return true
}
