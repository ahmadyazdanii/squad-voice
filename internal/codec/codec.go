// Package codec is a thin wrapper over gopus configured for SquadVoice voice:
// 48 kHz mono, 20 ms frames, VoIP, CBR. The bitrate follows the user's voice
// quality setting, and in-band FEC is switched on only while there is loss.
package codec

import (
	"errors"
	"fmt"

	"github.com/thesyncim/gopus"
)

const (
	SampleRate   = 48000
	FrameSamples = 960 // 20 ms at 48 kHz, mono
	// LegacyBitrate and LegacyPacketBytes are what v1.0.0 sent: 40 kbps CBR,
	// 100 bytes per frame, always with FEC. Receivers must keep accepting it.
	LegacyBitrate     = 40000
	LegacyPacketBytes = 100
	// MaxPacketBytes is the minimum dst size callers should provide to Encode.
	MaxPacketBytes = 400
)

var (
	ErrFrameSize = errors.New("codec: pcm must hold exactly 960 samples")
	ErrDecoder   = errors.New("codec: decoder failure")
	ErrEncoder   = errors.New("codec: encoder failure")
)

// Quality is the user's voice quality setting. It sets the CBR bitrate of what
// this user sends. The zero value is Medium.
type Quality int

// Qualities.
const (
	QualityMedium Quality = iota
	QualityLow
	QualityHigh
)

// ParseQuality maps the stored name to a Quality; anything unknown is Medium.
func ParseQuality(s string) Quality {
	switch s {
	case "low":
		return QualityLow
	case "high":
		return QualityHigh
	}
	return QualityMedium
}

func (q Quality) String() string {
	switch q {
	case QualityLow:
		return "low"
	case QualityHigh:
		return "high"
	}
	return "medium"
}

// Bitrate returns the CBR bitrate in bit/s. While FEC is on the rate is
// higher, because the redundancy takes its share out of the packet.
func (q Quality) Bitrate(fec bool) int {
	switch q {
	case QualityLow:
		if fec {
			return fecRateLow
		}
		return 20000
	case QualityHigh:
		return 40000
	}
	if fec {
		return fecRateMedium
	}
	return 28000
}

// Rates used while FEC is on (high keeps 40 kbps).
const (
	fecRateLow    = 24000
	fecRateMedium = 32000
)

// minLBRRHint is the lowest packet-loss hint given to the encoder while FEC is on.
// Measured on speech: at a hint of 5 libopus (as ported in gopus) picks a mode
// whose packets carry no FEC at 24 and 28 kbps, and FEC in only 89% of the
// active frames at 32 kbps; from 6 on, 99% carry it at every rate.
const minLBRRHint = 6

// PacketSize is the size in bytes of every CBR packet at the given bitrate
// (bitrate * 20 ms / 8).
func PacketSize(bitrate int) int { return bitrate / 400 }

// Settings are the encoder parameters that change while running.
type Settings struct {
	Bitrate int  // bit/s, CBR
	FEC     bool // in-band FEC (LBRR)
	LossPct int  // expected packet loss hint, 0..100; only used with FEC
	// Complexity 0..10; 0 means 10.
	Complexity int
}

// Settings returns the encoder settings for q at complexity 10.
func (q Quality) Settings(fec bool, lossPct int) Settings {
	if !fec {
		lossPct = 0
	}
	return Settings{Bitrate: q.Bitrate(fec), FEC: fec, LossPct: lossPct, Complexity: 10}
}

// Encoder is not safe for concurrent use.
type Encoder struct {
	enc *gopus.Encoder
	cur Settings
}

// NewEncoder returns an encoder at the medium quality, FEC off, complexity 10.
func NewEncoder() (*Encoder, error) {
	e, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  SampleRate,
		Channels:    1,
		Application: gopus.ApplicationVoIP,
	})
	if err != nil {
		return nil, err
	}
	if err := e.SetFrameSize(FrameSamples); err != nil {
		return nil, err
	}
	if err := e.SetBitrateMode(gopus.BitrateModeCBR); err != nil {
		return nil, err
	}
	if err := e.SetSignal(gopus.SignalVoice); err != nil {
		return nil, err
	}
	enc := &Encoder{enc: e, cur: Settings{Bitrate: -1, LossPct: -1, Complexity: -1}}
	if err := enc.Apply(QualityMedium.Settings(false, 0)); err != nil {
		return nil, err
	}
	return enc, nil
}

// Apply changes the encoder settings. Only fields that differ from the current
// ones are touched, so calling it every frame is cheap. It does not allocate.
func (e *Encoder) Apply(s Settings) error {
	if s.Complexity == 0 {
		s.Complexity = 10
	}
	if !s.FEC {
		s.LossPct = 0
	}
	if s.FEC && s.LossPct < minLBRRHint {
		s.LossPct = minLBRRHint
	}
	if s.Bitrate != e.cur.Bitrate {
		if err := e.enc.SetBitrate(s.Bitrate); err != nil {
			return err
		}
		e.cur.Bitrate = s.Bitrate
	}
	if s.Complexity != e.cur.Complexity {
		if err := e.enc.SetComplexity(s.Complexity); err != nil {
			return err
		}
		e.cur.Complexity = s.Complexity
	}
	if s.FEC != e.cur.FEC || e.cur.LossPct < 0 {
		mode := gopus.InBandFECDisabled
		if s.FEC {
			mode = gopus.InBandFECEnabled
		}
		if err := e.enc.SetInBandFEC(mode); err != nil {
			return err
		}
		e.cur.FEC = s.FEC
	}
	if s.LossPct != e.cur.LossPct {
		if err := e.enc.SetPacketLoss(s.LossPct); err != nil {
			return err
		}
		e.cur.LossPct = s.LossPct
	}
	return nil
}

// Current returns the settings in effect.
func (e *Encoder) Current() Settings { return e.cur }

// Encode encodes one 960-sample frame into dst and returns the packet length.
// dst should be at least MaxPacketBytes long. It does not allocate.
func (e *Encoder) Encode(pcm []float32, dst []byte) (n int, err error) {
	if len(pcm) != FrameSamples {
		return 0, ErrFrameSize
	}
	defer func() {
		if r := recover(); r != nil {
			e.enc.Reset()
			n, err = 0, fmt.Errorf("%w: panic: %v", ErrEncoder, r)
		}
	}()
	return e.enc.Encode(pcm, dst)
}

// Reset clears the encoder state, e.g. at the start of a talkspurt.
func (e *Encoder) Reset() { e.enc.Reset() }

// Decoder is not safe for concurrent use.
type Decoder struct {
	dec *gopus.Decoder
}

func NewDecoder() (*Decoder, error) {
	d, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(SampleRate, 1))
	if err != nil {
		return nil, err
	}
	return &Decoder{dec: d}, nil
}

func (d *Decoder) run(pkt []byte, pcm []float32, fec bool) (err error) {
	if len(pcm) != FrameSamples {
		return ErrFrameSize
	}
	// A panic inside the decoder (corrupt packet) must not take the process
	// down; state may be inconsistent afterwards, so reset it.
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

// DecodeFEC recovers the frame that preceded nextPkt (the lost one) from the
// in-band FEC data of nextPkt. If nextPkt carries no LBRR data the decoder
// conceals instead. nextPkt must still be passed to Decode afterwards.
func (d *Decoder) DecodeFEC(nextPkt []byte, pcm []float32) error {
	if len(nextPkt) == 0 {
		return ErrDecoder
	}
	return d.run(nextPkt, pcm, true)
}

// PLC conceals one lost frame without any packet.
func (d *Decoder) PLC(pcm []float32) error {
	return d.run(nil, pcm, false)
}

// Decode decodes pkt into pcm (960 samples).
func (d *Decoder) Decode(pkt []byte, pcm []float32) error {
	if len(pkt) == 0 {
		return ErrDecoder
	}
	return d.run(pkt, pcm, false)
}

// HasFEC reports whether pkt carries in-band FEC (LBRR) data for the frame
// before it. CELT-only packets never do.
func HasFEC(pkt []byte) bool { return gopus.PacketHasLBRR(pkt) }

// Reset clears the decoder state.
func (d *Decoder) Reset() { d.dec.Reset() }

// HasFEC reports whether pkt carries in-band FEC data; it exists so that
// consumers can depend on an interface rather than the package function.
func (d *Decoder) HasFEC(pkt []byte) bool { return HasFEC(pkt) }
